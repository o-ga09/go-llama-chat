package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// アプリの設定と記録を置く場所。プロフィールと同じ隠しフォルダーを使う。
const (
	settingsName = ".go-llama-chat/claude.json"
	logName      = ".go-llama-chat/delegations.jsonl"
)

// ErrInvalidSettings は設定の値が不正なことを表す。
var ErrInvalidSettings = errors.New("invalid claude settings")

// Mode は確認の仕方。名前と意味をClaude Codeの権限モードに合わせる。
type Mode string

const (
	// ModeManual は、任せる前と、新しい相手に接続する前に確認する。
	ModeManual Mode = "manual"
	// ModeAuto は確認しない。操作の安全性はClaude Codeの自動判定に任せる。
	ModeAuto Mode = "auto"
	// ModeBypass は確認も自動判定もしない。
	ModeBypass Mode = "bypassPermissions"
)

// Asks は利用者に確認するかを返す。
func (m Mode) Asks() bool {
	return m != ModeAuto && m != ModeBypass
}

var models = []string{"", "opus", "sonnet", "haiku"}

// Settings は委任の設定。
type Settings struct {
	Mode Mode `json:"mode"`
	// Suggest は、手元のモデルの判断でClaudeに任せるか。falseなら、利用者が指定したときだけ任せる。
	Suggest bool `json:"suggest"`
	// Model はClaude Codeのモデルの別名。空ならClaude Codeの既定を使う。
	Model string `json:"model"`
	// AllowedHosts は、確認せずに接続してよい相手のID（HostGroupのID）。
	AllowedHosts []string `json:"allowedHosts"`
}

// Validate は値の組み合わせを確かめる。
func (s Settings) Validate() error {
	if !slices.Contains([]Mode{ModeManual, ModeAuto, ModeBypass}, s.Mode) || !slices.Contains(models, s.Model) {
		return ErrInvalidSettings
	}
	return nil
}

// SettingsStore は保存先の .go-llama-chat/claude.json に設定を保存する。
type SettingsStore struct {
	data         storage.Store
	userSettings string
}

func newSettingsStore(data storage.Store, userSettings string) *SettingsStore {
	return &SettingsStore{data: data, userSettings: userSettings}
}

// Get は設定を返す。まだ選んでいなければ、確認の仕方は普段のClaude Codeの設定に合わせる。
func (s *SettingsStore) Get() (Settings, error) {
	data, err := s.data.Read(context.Background(), settingsName)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Settings{}, fmt.Errorf("read claude settings: %w", err)
	}
	return s.decode(data)
}

func (s *SettingsStore) decode(data []byte) (Settings, error) {
	settings := Settings{Suggest: true, AllowedHosts: []string{}}
	if data != nil {
		if err := json.Unmarshal(data, &settings); err != nil {
			return Settings{}, fmt.Errorf("decode claude settings: %w", err)
		}
	}
	if settings.Mode == "" {
		settings.Mode = inheritedMode(s.userSettings)
	}
	return settings, nil
}

// Update は読み込み・fnの適用・保存を不可分に行い、更新後の設定を返す。
func (s *SettingsStore) Update(fn func(*Settings)) (Settings, error) {
	var updated Settings
	err := s.data.Update(context.Background(), settingsName, func(old []byte) ([]byte, error) {
		settings, err := s.decode(old)
		if err != nil {
			return nil, err
		}
		fn(&settings)
		if err := settings.Validate(); err != nil {
			return nil, err
		}
		updated = settings
		return json.MarshalIndent(settings, "", "  ")
	})
	if err != nil {
		return Settings{}, fmt.Errorf("update claude settings: %w", err)
	}
	return updated, nil
}

// inheritedMode はClaude Codeの設定の permissions.defaultMode を読む。
// このアプリにない種類や、読めない設定なら、確認する。
func inheritedMode(path string) Mode {
	var user struct {
		Permissions struct {
			DefaultMode Mode `json:"defaultMode"`
		} `json:"permissions"`
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &user) != nil || user.Permissions.DefaultMode.Asks() {
		return ModeManual
	}
	return user.Permissions.DefaultMode
}
