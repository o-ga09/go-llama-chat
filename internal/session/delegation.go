package session

import "time"

// DelegationStatus はClaudeへの委任の進み具合。
type DelegationStatus string

const (
	// DelegationSetup は、Claudeを使う準備ができておらず、設定を案内している状態。
	DelegationSetup DelegationStatus = "setup"
	// DelegationProposed は、任せるかどうかの返事を待っている状態。
	DelegationProposed DelegationStatus = "proposed"
	DelegationRunning  DelegationStatus = "running"
	// DelegationWaiting は、接続の許可を待って作業が止まっている状態。
	DelegationWaiting DelegationStatus = "waiting"
	DelegationDone    DelegationStatus = "done"
	DelegationFailed  DelegationStatus = "failed"
	DelegationStopped DelegationStatus = "stopped"
)

// Delegation は、発言への応答をClaudeに任せた経過と結果。
type Delegation struct {
	ID     string           `json:"id"`
	Status DelegationStatus `json:"status"`
	// Reason は、手元のモデルで答えずに任せる理由。利用者がClaudeを指定したときは空。
	Reason string `json:"reason,omitempty"`
	Model  string `json:"model,omitempty"`
	// Sent はAnthropicに送ったものの名前。
	Sent  []string         `json:"sent,omitempty"`
	Steps []DelegationStep `json:"steps,omitempty"`
	Files []DelegationFile `json:"files,omitempty"`
	// Repository は、作業した後のリポジトリの状態。
	Repository *DelegationRepository `json:"repository,omitempty"`
	// Access は、許可を待っている接続。
	Access *AccessRequest `json:"access,omitempty"`
	// Hosts は、Claude自身の通信を除く、作業中に接続した相手。
	Hosts      []string  `json:"hosts,omitempty"`
	StartedAt  time.Time `json:"startedAt,omitzero"`
	DurationMS int64     `json:"durationMs,omitempty"`
	Error      string    `json:"error,omitempty"`
	// ClaudeSessionID はClaude Code側の会話。続きを頼むときに使う。
	ClaudeSessionID string `json:"claudeSessionId,omitempty"`
}

// StepStatus は作業の1手順の状態。
type StepStatus string

const (
	StepRunning StepStatus = "running"
	StepDone    StepStatus = "done"
	StepFailed  StepStatus = "failed"
)

// DelegationStep は作業の1手順。
type DelegationStep struct {
	ID     string     `json:"id"`
	Label  string     `json:"label"`
	Code   string     `json:"code,omitempty"`
	Status StepStatus `json:"status"`
}

// DelegationFile は、作業で作られたか書き換えられたファイル。
type DelegationFile struct {
	// Path は作業場所からの相対パス。
	Path string `json:"path"`
	Size int64  `json:"size"`
	// SavedPath はVaultに保存した先。保存していなければ空。
	SavedPath string `json:"savedPath,omitempty"`
	// StoredPath は、作業環境が別のマシンにあるとき、画面から見るために写しておいた場所。
	StoredPath string `json:"storedPath,omitempty"`
	// Expired は、保存しないまま作業場所がなくなったこと。応答のたびに求め、保存はしない。
	Expired bool `json:"expired,omitempty"`
}

// CodeRepository は、会話で扱うリポジトリ。どちらか一方だけが入る。
type CodeRepository struct {
	// Path は、このパソコンにあるリポジトリ。
	Path string `json:"path,omitempty"`
	// GitHub は「所有者/名前」。
	GitHub string `json:"github,omitempty"`
	// Tree は、この会話の作業フォルダーの名前。最初の作業の後に決まる。
	Tree string `json:"tree,omitempty"`
}

// DelegationRepository は、作業した後のリポジトリの状態。
type DelegationRepository struct {
	Name   string `json:"name"`
	Branch string `json:"branch"`
	// Commits は、作業を始めてから増えたコミットの数。
	Commits int `json:"commits"`
	// Uncommitted は、コミットしていないファイルの数。
	Uncommitted int `json:"uncommitted"`
	// Importable は、手元のリポジトリに取り込めること。
	Importable bool `json:"importable,omitempty"`
	// Imported は、取り込んだブランチの名前。
	Imported []string `json:"imported,omitempty"`
}

// AccessRequest は、接続や操作の許可の求め。
type AccessRequest struct {
	ID string `json:"id"`
	// GroupID は、「次からは確認しない」で設定に覚えるもの。
	GroupID string `json:"groupId,omitempty"`
	// Kind は操作の種類。空なら接続。
	Kind  string   `json:"kind,omitempty"`
	Label string   `json:"label"`
	Hosts []string `json:"hosts"`
	// Detail は、許可を求めるきっかけになった操作。
	Detail string `json:"detail,omitempty"`
}

// Active は作業中か、作業の途中で返事を待っているかを返す。
func (d *Delegation) Active() bool {
	return d != nil && (d.Status == DelegationRunning || d.Status == DelegationWaiting)
}

// NewDelegationID は委任のIDを発行する。
func NewDelegationID() string {
	return "dlg-" + randomHex(8)
}

// Message はIDの発言を返す。なければnilを返す。
func (s *Session) Message(id string) *Message {
	for i := range s.Messages {
		if s.Messages[i].ID == id {
			return &s.Messages[i]
		}
	}
	return nil
}
