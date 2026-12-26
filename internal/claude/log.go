package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage"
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

// Log は保存先の .go-llama-chat/delegations.jsonl に、委任の記録を追記する。
//
// 途中でアプリが終了しても残るよう、開始時と終了時の2回書く。読むときは、同じIDの後の行を優先する。
type Log struct {
	data storage.Store
}

func newLog(data storage.Store) *Log {
	return &Log{data: data}
}

// Append は記録を1行追記する。
func (l *Log) Append(entry LogEntry) error {
	line, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("encode delegation log: %w", err)
	}
	if err := l.data.Append(context.Background(), logName, append(line, '\n')); err != nil {
		return fmt.Errorf("write delegation log: %w", err)
	}
	return nil
}

// List は新しい順に返す。
func (l *Log) List() ([]LogEntry, error) {
	data, err := l.data.Read(context.Background(), logName)
	if errors.Is(err, fs.ErrNotExist) {
		return []LogEntry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read delegation log: %w", err)
	}

	entries, index := []LogEntry{}, map[string]int{}
	for line := range bytes.Lines(data) {
		var entry LogEntry
		if err := json.Unmarshal(line, &entry); err != nil {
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
	slices.SortStableFunc(entries, func(a, b LogEntry) int { return b.StartedAt.Compare(a.StartedAt) })
	return entries, nil
}
