//go:build cloudbench

// Package cloudbench は、Cloud Runでの実測（#17）の結果を、1行ずつのJSONで書き出す。
//
// ビルドタグ cloudbench を付けたときだけ使う。アプリには含まれない。
package cloudbench

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Start は、プロセスが動き始めた時刻。
var Start = time.Now()

// Report は計測した値を書き出す。Cloud Loggingは、1行のJSONを項目ごとに分けて記録する。
func Report(name string, values map[string]any) {
	line := map[string]any{
		"bench": name,
		"at":    time.Now().UTC().Format(time.RFC3339Nano),
		// 起動してからの時間。
		"since_start": round(time.Since(Start)),
	}
	for key, value := range values {
		if d, ok := value.(time.Duration); ok {
			value = round(d)
		}
		line[key] = value
	}
	data, err := json.Marshal(line)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(data))
}

func round(d time.Duration) float64 { return float64(d.Milliseconds()) / 1000 }

// Host は、計測したマシンを表す。Cloud RunのCPUの種類は、起動のたびに変わることがある。
func Host() map[string]any {
	host := map[string]any{"os": runtime.GOOS, "arch": runtime.GOARCH, "cpus": runtime.NumCPU()}
	if model := procField("/proc/cpuinfo", "model name"); model != "" {
		host["cpu_model"] = model
	}
	return host
}

// WatchMemory は、止めるまでメモリの使用量を見張る。stopは最大値（MiB）を返す。
//
// Cloud Runでは書き込んだファイルもメモリを使うため、プロセスの分だけでなく、マシン全体の使用量も測る。
func WatchMemory() (stop func() map[string]any) {
	done, result := make(chan struct{}), make(chan int64)
	go func() {
		var peak int64
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			peak = max(peak, kib("MemTotal")-kib("MemAvailable"))
			select {
			case <-ticker.C:
			case <-done:
				result <- peak
				return
			}
		}
	}()
	return func() map[string]any {
		close(done)
		values := map[string]any{"process_peak_mib": maxRSS() >> 20}
		if peak := <-result; peak > 0 {
			values["machine_peak_mib"] = peak >> 10
			values["machine_total_mib"] = kib("MemTotal") >> 10
			values["files_in_memory_mib"] = kib("Shmem") >> 10
		}
		return values
	}
}

func maxRSS() int64 {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0
	}
	if runtime.GOOS == "darwin" {
		return usage.Maxrss
	}
	return usage.Maxrss << 10
}

func kib(name string) int64 {
	value, _, _ := strings.Cut(procField("/proc/meminfo", name), " ")
	n, _ := strconv.ParseInt(value, 10, 64) // Linuxでなければ0になる
	return n
}

func procField(path, name string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if key, value, ok := strings.Cut(scanner.Text(), ":"); ok && strings.TrimSpace(key) == name {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
