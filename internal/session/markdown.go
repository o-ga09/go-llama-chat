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
		fmt.Fprintf(&b, "\n## %s\n", roleHeadings[m.Role])
		if len(m.Attachments) > 0 {
			b.WriteByte('\n')
		}
		for _, a := range m.Attachments {
			b.WriteString(attachmentLink(s.ID, a) + "\n")
		}
		if content := strings.TrimSpace(m.Content); content != "" || len(m.Attachments) == 0 {
			fmt.Fprintf(&b, "\n%s\n", content)
		}
	}
	return b.Bytes()
}

var linkTextEscaper = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`)

// attachmentLink はノートからの相対リンクを作る。Obsidianが表示できる種類は埋め込みにする。
func attachmentLink(sessionID string, a Attachment) string {
	link := fmt.Sprintf("[%s](%s/%s/%s)", linkTextEscaper.Replace(a.Name), attachmentsDir, sessionID, a.ID)
	kind, _, _ := strings.Cut(a.MediaType, "/")
	if kind == "image" || kind == "video" || kind == "audio" || a.MediaType == "application/pdf" {
		return "!" + link
	}
	return link
}

// yamlString は文字列をYAMLの二重引用符形式にする。JSON文字列はYAMLとしても有効。
func yamlString(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // 文字列のエンコードは失敗しない
	return strings.TrimSpace(b.String())
}
