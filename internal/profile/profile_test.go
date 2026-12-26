package profile_test

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/profile"
	"github.com/o-ga09/go-llama-chat/internal/storage"
)

const pngHeader = "\x89PNG\r\n\x1a\n"

func dataURL(mediaType, content string) string {
	return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString([]byte(content))
}

func TestProfile_User(t *testing.T) {
	custom := dataURL("image/png", pngHeader)
	google := &profile.GoogleAccount{Name: "山田 太郎", Picture: "https://example.com/a.png"}
	tests := []struct {
		name    string
		profile profile.Profile
		want    profile.User
	}{
		{"正常系: 未設定なら空（画面の既定のアイコンを使う）", profile.Profile{}, profile.User{}},
		{"正常系: 設定した画像を使う", profile.Profile{UserIcon: custom}, profile.User{Icon: custom}},
		{"正常系: Google連携中は設定した画像より優先する", profile.Profile{UserIcon: custom, Google: google}, profile.User{Name: "山田 太郎", Icon: "https://example.com/a.png"}},
		{"正常系: Googleに画像がなければ設定した画像を使う", profile.Profile{UserIcon: custom, Google: &profile.GoogleAccount{Name: "山田"}}, profile.User{Name: "山田", Icon: custom}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.profile.User())
		})
	}
}

func TestValidateIcon(t *testing.T) {
	tests := []struct {
		name, icon string
		wantErr    bool
	}{
		{name: "正常系: PNG", icon: dataURL("image/png", pngHeader)},
		{name: "正常系: JPEG", icon: dataURL("image/jpeg", "\xff\xd8\xff\xe0")},
		{name: "正常系: WebP", icon: dataURL("image/webp", "RIFF\x00\x00\x00\x00WEBPVP8 ")},
		{name: "異常系: 空", icon: "", wantErr: true},
		{name: "異常系: 外部のURL", icon: "https://example.com/a.png", wantErr: true},
		{name: "異常系: SVG", icon: dataURL("image/svg+xml", "<svg/>"), wantErr: true},
		{name: "異常系: 中身が画像ではない", icon: dataURL("image/png", "<html>"), wantErr: true},
		{name: "異常系: base64ではない", icon: "data:image/png;base64,***", wantErr: true},
		{name: "異常系: 大きすぎる", icon: dataURL("image/png", pngHeader+strings.Repeat("x", 256<<10)), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := profile.ValidateIcon(tt.icon)
			if tt.wantErr {
				assert.ErrorIs(t, err, profile.ErrInvalid)
				return
			}
			assert.NoError(t, err)
		})
	}
}

func TestGoogleAccount_Validate(t *testing.T) {
	assert.NoError(t, profile.GoogleAccount{Name: "山田", Picture: "https://example.com/a.png"}.Validate())
	assert.NoError(t, profile.GoogleAccount{}.Validate(), "名前と画像は返らないことがある")
	assert.ErrorIs(t, profile.GoogleAccount{Picture: "http://example.com/a.png"}.Validate(), profile.ErrInvalid)
	assert.ErrorIs(t, profile.GoogleAccount{Picture: "javascript:alert(1)"}.Validate(), profile.ErrInvalid)
}

func TestStoreRepository(t *testing.T) {
	vault := t.TempDir()
	repo := profile.NewStoreRepository(storage.NewDir(vault))

	got, err := repo.Get(t.Context())
	require.NoError(t, err, "まだ保存していなくても読めること")
	assert.Equal(t, profile.Profile{}, got)

	want := profile.Profile{AgentIcon: dataURL("image/png", pngHeader), Google: &profile.GoogleAccount{Name: "山田"}}
	updated, err := repo.Update(t.Context(), func(p *profile.Profile) { *p = want })
	require.NoError(t, err)
	assert.Equal(t, want, updated)

	got, err = profile.NewStoreRepository(storage.NewDir(vault)).Get(t.Context())
	require.NoError(t, err)
	assert.Equal(t, want, got)

	entries, err := os.ReadDir(filepath.Join(vault, ".go-llama-chat"))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "profile.json", entries[0].Name())
}
