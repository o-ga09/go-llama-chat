//go:build cloudbench

package claude

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	linux "github.com/goccy/go-linux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/cloudbench"
)

// Cloud Runでの実測（#17）。Claudeへのログインはしない。使い方は scripts/cloudrun-bench/bench.sh を見ること。

// newBenchClient は、-prepare-claude で用意した本物の環境を使うClientを作る。
func newBenchClient(t *testing.T) *Client {
	t.Helper()
	dir := t.TempDir()
	cfg, err := DefaultConfig(filepath.Join(dir, "vault"))
	require.NoError(t, err)
	if cache := os.Getenv("CLOUDBENCH_CACHE"); cache != "" {
		cfg.CacheDir = cache
	}
	// 計測するマシンの設定やログイン情報は使わない。
	cfg.ConfigDir, cfg.DataDir = filepath.Join(dir, "config"), filepath.Join(dir, "data")
	cfg.UserDir, cfg.UserMCP = filepath.Join(dir, "none"), filepath.Join(dir, "none.json")
	cfg.HostClaude, cfg.GitHubToken = "", nil
	c, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, c.Close()) })
	require.Equal(t, EnvironmentReady, c.env.status().State, "先に server -prepare-claude を実行すること")
	return c
}

func benchLaunch(t *testing.T, c *Client, inputs ...Input) *live {
	t.Helper()
	dir, _, err := c.Workspaces.prepare(sessionID, inputs)
	require.NoError(t, err)
	l, err := c.launch(guest{workDir: dir}, Settings{Mode: ModeBypass})
	require.NoError(t, err)
	t.Cleanup(l.close)
	return l
}

// TestCloudBoot は、プロセスが動き始めてから、Claude Codeが依頼を受け取るまでを測る。
func TestCloudBoot(t *testing.T) {
	cloudbench.Report("boot.process_started", cloudbench.Host())
	stop := cloudbench.WatchMemory()
	c := newBenchClient(t)
	cloudbench.Report("boot.environment_loaded", nil)
	l := benchLaunch(t, c)
	cloudbench.Report("boot.linux_ready", nil)
	require.NoError(t, l.ensureProcess(t.Context(), l.args(Settings{Mode: ModeBypass}), l.dir(), ""))
	require.NoError(t, l.proc.send(userMessage("ping")))
	for line := range l.proc.lines {
		if line.Type == "system" && line.Subtype == "init" {
			cloudbench.Report("boot.claude_accepted", nil)
		}
		if line.Type == "result" {
			// ログインしていないので、推論はせずに断られる。
			cloudbench.Report("boot.claude_answered", map[string]any{"result": line.Result})
			cloudbench.Report("boot.memory", stop())
			return
		}
	}
	t.Fatalf("claude ended without a result: %s", l.proc.stderr)
}

// TestCloudJIT は、JITが効いているかを確かめる。使えないホストでは、エラーにならずに遅いまま動くため、速さで比べる。
func TestCloudJIT(t *testing.T) {
	cloudbench.Report("jit.host", cloudbench.Host())
	c := newBenchClient(t)
	image, _, err := c.env.files()
	require.NoError(t, err)
	took := map[linux.JIT]time.Duration{}
	for _, jit := range []linux.JIT{linux.NoJIT, linux.BasicBlockJIT} {
		vm, err := linux.New(linux.Config{
			Image: image, Limits: linux.Limits{MemoryBytes: memoryBytes},
			CPU: linux.CPUConfig{Count: 1, JIT: jit}, Process: linux.ProcessConfig{User: "root"},
		})
		require.NoError(t, err)
		for name, script := range map[string]string{
			"shell_loop": `i=0; while [ $i -lt 100000 ]; do i=$((i+1)); done`,
			"sha256sum":  `head -c 20000000 /dev/zero | sha256sum`,
			"python":     `python3 -c 'print(sum(i*i for i in range(200000)))'`,
		} {
			started := time.Now()
			res, err := vm.Exec(t.Context(), "sh", "-c", script)
			require.NoError(t, err)
			require.Zero(t, res.ExitCode, res.Stderr)
			took[jit] += time.Since(started)
			cloudbench.Report("jit."+name, map[string]any{"jit": jit.String(), "seconds": time.Since(started)})
		}
		require.NoError(t, vm.Close())
	}
	assert.Less(t, took[linux.BasicBlockJIT], took[linux.NoJIT], "JITが効いていること")
}

type benchStep struct{ name, script string }

// TestCloudGo は、作業環境の中で、このリポジトリのGoのビルドとテストにかかる時間を測る。
func TestCloudGo(t *testing.T) {
	const packages = "./internal/session ./internal/profile ./internal/config"
	benchWork(t, "go", []benchStep{
		{"download", "go list -deps -test " + packages + " > /dev/null"},
		{"build_cold", "go build " + packages},
		{"test_cold", "go test " + packages},
		{"test_again", "go test -count=1 " + packages},
	})
}

// TestCloudWeb は、作業環境の中で、このリポジトリの画面のビルドとテストにかかる時間を測る。
func TestCloudWeb(t *testing.T) {
	benchWork(t, "web", []benchStep{
		{"install", "cd web && pnpm install --frozen-lockfile"},
		{"typecheck", "cd web && pnpm typecheck"},
		{"test", "cd web && pnpm test"},
		{"build", "cd web && pnpm build"},
	})
}

func benchWork(t *testing.T, kind string, steps []benchStep) {
	t.Helper()
	cloudbench.Report(kind+".host", cloudbench.Host())
	stop := cloudbench.WatchMemory()
	archive := os.Getenv("CLOUDBENCH_SOURCE")
	require.NotEmpty(t, archive, "CLOUDBENCH_SOURCE に、git archive で作ったtarを指定すること")
	c := newBenchClient(t)
	l := benchLaunch(t, c, Input{Name: "source.tar", Open: func() (io.ReadCloser, error) { return os.Open(archive) }})
	for _, step := range append([]benchStep{{"extract", "tar xf source.tar"}}, steps...) {
		started := time.Now()
		res, err := l.vm.Exec(t.Context(), "sh", "-c", step.script)
		require.NoError(t, err)
		values := map[string]any{"seconds": time.Since(started), "exit_code": res.ExitCode}
		if res.ExitCode != 0 {
			// 遅さのためにテストが時間切れになることもある。それも結果なので、止めずに続ける。
			output := &tail{limit: 1500}
			_, _ = io.WriteString(output, res.Stdout+res.Stderr)
			values["output"] = output.String()
		}
		cloudbench.Report(kind+"."+step.name, values)
	}
	cloudbench.Report(kind+".memory", stop())
}
