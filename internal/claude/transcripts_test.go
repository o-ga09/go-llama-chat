package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// transcriptScript は、Claude Codeと同じ場所に会話を記録し、続きを頼まれたら前の記録を答える。
const transcriptScript = `
echo "$@" > .args
file=$CLAUDE_CONFIG_DIR/projects/-work/claude-1.jsonl
mkdir -p "${file%/*}"
[ -f "$file" ] && kept=$(cat "$file") || kept=なし
` + readLine + `
echo '前の会話' >> "$file"
printf '書きかけ' >> "$file"
` + initLine + `
echo "{\"type\":\"result\",\"result\":\"$kept\"}"
`

func asJob(c *Client) { c.transcripts = &transcripts{data: c.Workspaces.data, configDir: c.configDir} }

func TestJobClient_CarriesConversationToNextJob(t *testing.T) {
	c := newTestClient(t, transcriptScript)
	asJob(c)
	assert.False(t, c.CanResume(t.Context(), "claude-1"))
	result, err := c.Run(t.Context(), manualTask("一つ目"), func(Event) {})
	require.NoError(t, err)
	assert.Equal(t, "なし", result.Reply)
	args, err := os.ReadFile(filepath.Join(c.Workspaces.root, sessionID, ".args"))
	require.NoError(t, err)
	assert.Contains(t, string(args), "CIに任せて")

	// 次のジョブには、ディスクの中身が残っていない。
	next := newTestClient(t, transcriptScript)
	next.Workspaces.data = c.Workspaces.data
	asJob(next)
	for _, id := range []string{"", "unknown", "../claude-1"} {
		assert.False(t, next.CanResume(t.Context(), id), id)
	}
	require.True(t, next.CanResume(t.Context(), "claude-1"))
	task := manualTask("二つ目")
	task.Resume = "claude-1"
	result, err = next.Run(t.Context(), task, func(Event) {})
	require.NoError(t, err)
	assert.Equal(t, "前の会話", result.Reply, "書きかけの行を除いて引き継ぐこと")
}

func TestLocalClient_KeepsConversationOnDisk(t *testing.T) {
	c := newTestClient(t, transcriptScript)
	_, err := c.Run(t.Context(), manualTask("やって"), func(Event) {})
	require.NoError(t, err)
	assert.True(t, c.CanResume(t.Context(), "claude-1"))
	_, err = c.Workspaces.data.Read(t.Context(), transcriptName("claude-1"))
	require.ErrorIs(t, err, os.ErrNotExist, "会話の記録をVaultに書き出さないこと")
	args, err := os.ReadFile(filepath.Join(c.Workspaces.root, sessionID, ".args"))
	require.NoError(t, err)
	assert.NotContains(t, string(args), "CIに任せて")
}

func TestWorkspaceNote_TellsWhatIsLeft(t *testing.T) {
	c := &Client{}
	assert.Contains(t, c.workspaceNote(false, true), "リポジトリの変更は残っています")
	c.transcripts = &transcripts{}
	assert.Contains(t, c.workspaceNote(false, true), "作り直しました", "次のジョブには、リポジトリの変更が残っていない")
}
