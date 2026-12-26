package claude

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHostGitHubToken_FromEnvironment(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // ghがない
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "token\n")

	token, err := hostGitHubToken(t.Context())

	require.NoError(t, err)
	assert.Equal(t, "token", token, "Secret Managerに改行ごと保存しても使えること")

	t.Setenv("GH_TOKEN", "")
	_, err = hostGitHubToken(t.Context())
	assert.Error(t, err)
}
