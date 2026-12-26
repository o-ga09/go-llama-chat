package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

var roleHeadings = map[Role]string{
	RoleUser:      "User",
	RoleAssistant: "Assistant",
}

// renderMarkdown はセッションをObsidianで閲覧できるノートに変換する。
func renderMarkdown(s *Session) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, `---
id: %s
title: %s
created: %s
updated: %s
pinned: %t
tags:
  - chat
---

# %s
`, s.ID, yamlString(s.Title), s.CreatedAt.Format(time.RFC3339), s.UpdatedAt.Format(time.RFC3339), s.Pinned, s.Title)
	for _, m := range s.Messages {
		fmt.Fprintf(&b, "\n## %s\n\n%s\n", roleHeadings[m.Role], strings.TrimSpace(m.Content))
	}
	return b.Bytes()
}

// yamlString は文字列をYAMLの二重引用符形式にする。JSON文字列はYAMLとしても有効。
func yamlString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // 文字列のエンコードは失敗しない
	return strings.TrimSpace(b.String())
}
