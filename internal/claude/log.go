package claude

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

// LogEntry は委任1回分の記録。
type LogEntry struct {
	ID           string                   `json:"id"`
	SessionID    string                   `json:"sessionId"`
	SessionTitle string                   `json:"sessionTitle"`
	Sent         []string                 `json:"sent"`
	Model        string                   `json:"model"`
	Hosts        []string                 `json:"hosts"`
	StartedAt    time.Time                `json:"startedAt"`
	DurationMS   int64                    `json:"durationMs"`
	Status       session.DelegationStatus `json:"status"`
}

// Log はVault内の .go-llama-chat/delegations.jsonl に、委任の記録を追記する。
//
// 途中でアプリが終了しても残るよう、開始時と終了時の2回書く。読むときは、同じIDの後の行を優先する。
type Log struct {
	path string
	mu   sync.Mutex
}

func newLog(vault string) *Log {
	return &Log{path: filepath.Join(vault, settingsDir, "delegations.jsonl")}
}

// Append は記録を1行追記する。
func (l *Log) Append(entry LogEntry) error {
	line, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("encode delegation log: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return fmt.Errorf("create settings directory: %w", err)
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open delegation log: %w", err)
	}
	_, writeErr := f.Write(append(line, '\n'))
	return errors.Join(writeErr, f.Close())
}

// List は新しい順に返す。
func (l *Log) List() ([]LogEntry, error) {
	f, err := os.Open(l.path)
	if errors.Is(err, fs.ErrNotExist) {
		return []LogEntry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open delegation log: %w", err)
	}
	defer func() { _ = f.Close() }()

	entries, index := []LogEntry{}, map[string]int{}
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var entry LogEntry
		if err := json.Unmarshal(lines.Bytes(), &entry); err != nil {
			slog.Warn("skip unreadable delegation log", "error", err)
			continue
		}
		if i, ok := index[entry.ID]; ok {
			entries[i] = entry
			continue
		}
		index[entry.ID] = len(entries)
		entries = append(entries, entry)
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("read delegation log: %w", err)
	}
	slices.SortStableFunc(entries, func(a, b LogEntry) int { return b.StartedAt.Compare(a.StartedAt) })
	return entries, nil
}
