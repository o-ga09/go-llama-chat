// Package profile は画面に表示する、ユーザーとエージェントの名前とアイコンを扱う。
//
// 利用者は1人の前提で、プロフィールは1つだけ持つ。
package profile

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// ErrInvalid は受け取った値がアイコンやアカウントとして不正なことを表す。
var ErrInvalid = errors.New("invalid profile value")

const maxIconBytes = 256 << 10

var iconMediaTypes = []string{"image/png", "image/jpeg", "image/webp"}

// GoogleAccount はGoogleアカウントから取得した表示用の情報。
// 名前と画像は、アカウントによっては空になる。
type GoogleAccount struct {
	Name    string `json:"name"`
	Picture string `json:"picture"`
}

// Validate は画像のURLがhttpsであることを確かめる。
func (a GoogleAccount) Validate() error {
	if a.Picture == "" {
		return nil
	}
	if u, err := url.Parse(a.Picture); err != nil || u.Scheme != "https" || u.Host == "" {
		return ErrInvalid
	}
	return nil
}

// Profile は保存される設定。アイコンはdata URLで持ち、空なら画面の既定のアイコンを使う。
type Profile struct {
	UserIcon  string         `json:"userIcon"`
	AgentIcon string         `json:"agentIcon"`
	Google    *GoogleAccount `json:"google,omitempty"`
}

// User は画面に表示するユーザーの名前とアイコン。
type User struct {
	Name string `json:"name"`
	Icon string `json:"icon"`
}

// User はGoogleアカウント、設定した画像の順に、使えるものを選ぶ。
func (p Profile) User() User {
	if p.Google == nil {
		return User{Icon: p.UserIcon}
	}
	icon := p.Google.Picture
	if icon == "" {
		icon = p.UserIcon
	}
	return User{Name: p.Google.Name, Icon: icon}
}

// ValidateIcon は、小さなPNG・JPEG・WebPのdata URLだけを受け付ける。
func ValidateIcon(icon string) error {
	header, encoded, ok := strings.Cut(icon, ",")
	mediaType, isBase64 := strings.CutSuffix(strings.TrimPrefix(header, "data:"), ";base64")
	if !ok || !strings.HasPrefix(header, "data:") || !isBase64 || !slices.Contains(iconMediaTypes, mediaType) {
		return ErrInvalid
	}
	content, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(content) > maxIconBytes || http.DetectContentType(content) != mediaType {
		return ErrInvalid
	}
	return nil
}

// Repository はプロフィールの保存先を抽象化する。
type Repository interface {
	// Get は、まだ保存されていなければ空のProfileを返す。
	Get(ctx context.Context) (Profile, error)
	// Update は読み込み・fnの適用・保存を不可分に行い、更新後のProfileを返す。
	Update(ctx context.Context, fn func(*Profile)) (Profile, error)
}
