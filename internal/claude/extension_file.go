package claude

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// frontmatter は、Markdownの先頭に書く設定。順番を保つ。
type frontmatter []field

type field struct {
	key   string
	value any
}

func (f frontmatter) encode() (string, error) {
	if len(f) == 0 {
		return "", nil
	}
	node := yaml.Node{Kind: yaml.MappingNode}
	for _, field := range f {
		var value yaml.Node
		if n, ok := field.value.(*yaml.Node); ok {
			value = *n
		} else if err := value.Encode(field.value); err != nil {
			return "", err
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: field.key}, &value)
	}
	var b bytes.Buffer
	encoder := yaml.NewEncoder(&b)
	encoder.SetIndent(2)
	if err := errors.Join(encoder.Encode(&node), encoder.Close()); err != nil {
		return "", err
	}
	return strings.TrimSpace(b.String()), nil
}

// parseFrontmatter は、YAMLの項目を取り出す。
func parseFrontmatter(text string) (frontmatter, error) {
	var root yaml.Node
	err := yaml.Unmarshal([]byte(text), &root)
	if err != nil {
		// 「description: Use when: …」のように、YAMLとしては誤りでも、Claude Codeは読める。
		err = yaml.Unmarshal([]byte(quoteValues(text)), &root)
	}
	if err != nil {
		return nil, err
	}
	if root.Kind == 0 {
		return nil, nil
	}
	mapping := root.Content[0]
	if mapping.Kind != yaml.MappingNode {
		return nil, errors.New("not a mapping")
	}
	var fields frontmatter
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		fields = append(fields, field{mapping.Content[i].Value, mapping.Content[i+1]})
	}
	return fields, nil
}

// quoteValues は、1行に書いた値のうち、「: 」や「 #」を含むものを引用符で囲む。
func quoteValues(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		key, value, ok := strings.Cut(line, ": ")
		value = strings.TrimSpace(value)
		if !ok || value == "" || strings.ContainsAny(key, " \t#\"'") || strings.ContainsAny(value[:1], "\"'|>[{&*") {
			continue
		}
		if strings.Contains(value, ": ") || strings.Contains(value, " #") || strings.HasSuffix(value, ":") {
			lines[i] = key + ": '" + strings.ReplaceAll(value, "'", "''") + "'"
		}
	}
	return strings.Join(lines, "\n")
}

// parseOptions は、名前と説明のほかの設定を取り出す。
func parseOptions(text string) (frontmatter, error) {
	fields, err := parseFrontmatter(text)
	if err != nil {
		return nil, &InputError{"「そのほかの設定」を読めません。YAMLの「項目: 値」の形で書いてください。"}
	}
	return slices.DeleteFunc(fields, func(f field) bool { return f.key == "name" || f.key == "description" }), nil
}

type document struct{ name, description, options, content string }

// parseDocument は、Markdownを先頭の設定と本文に分ける。設定がなければ、すべてを本文とする。
func parseDocument(text string) (document, error) {
	text = strings.ReplaceAll(strings.TrimPrefix(text, "\ufeff"), "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return document{content: strings.TrimSpace(text)}, nil
	}
	head, body, ok := strings.Cut("\n"+rest+"\n", "\n---\n")
	if !ok {
		return document{content: strings.TrimSpace(text)}, nil
	}
	fields, err := parseFrontmatter(strings.TrimPrefix(head, "\n"))
	if err != nil {
		return document{}, &InputError{"ファイルの先頭の設定を読めません。YAMLの「項目: 値」の形になっているか、確かめてください。"}
	}
	d := document{content: strings.TrimSpace(body)}
	for _, f := range fields {
		if n, ok := f.value.(*yaml.Node); ok && n.Kind == yaml.ScalarNode {
			switch f.key {
			case "name":
				d.name = strings.TrimSpace(n.Value)
			case "description":
				d.description = strings.TrimSpace(n.Value)
			}
		}
	}
	fields = slices.DeleteFunc(fields, func(f field) bool { return f.key == "name" || f.key == "description" })
	d.options, err = fields.encode()
	return d, err
}

// ExtensionDraft は、ファイルから読み込んだ、登録する前の内容。
type ExtensionDraft struct {
	Extension
	// Skipped は、秘密を含みうるため外したファイル。
	Skipped []string `json:"skipped,omitempty"`
}

// ReadExtension は、Markdownか、スキルのフォルダーをまとめたzipを読む。登録はしない。
func ReadExtension(kind ExtensionKind, fileName string, data []byte) (ExtensionDraft, error) {
	draft := ExtensionDraft{Extension: Extension{Kind: kind, Files: []ExtensionFile{}}}
	base := path.Base(strings.ReplaceAll(fileName, "\\", "/"))
	name := strings.TrimSuffix(base, path.Ext(base))
	if strings.EqualFold(path.Ext(base), ".zip") {
		if kind != KindSkill {
			return draft, &InputError{"zipを読み込めるのは、スキルだけです。Markdownファイルを選んでください。"}
		}
		var err error
		if data, name, err = draft.readZip(data, name); err != nil {
			return draft, err
		}
	} else if strings.EqualFold(base, skillFile) {
		name = ""
	}
	if len(data) > maxExtensionBytes || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return draft, &InputError{"文字のファイルとして読めません。UTF-8のMarkdownファイルを選んでください。"}
	}
	d, err := parseDocument(string(data))
	if err != nil {
		return draft, err
	}
	draft.Name, draft.Description, draft.Options, draft.Content = d.name, d.description, d.options, d.content
	if draft.Name == "" || kind == KindCommand {
		draft.Name = name
	}
	return draft, nil
}

// readZip は、スキルのフォルダーを読み、SKILL.mdの中身とフォルダーの名前を返す。
func (d *ExtensionDraft) readZip(data []byte, name string) (document []byte, folder string, err error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, "", &InputError{"zipを読めません。壊れていないか、確かめてください。"}
	}
	root, err := skillRoot(archive.File)
	if err != nil {
		return nil, "", err
	}
	if root != "." {
		name = path.Base(root)
	}
	total := 0
	for _, f := range archive.File {
		if f.FileInfo().IsDir() || ignoredInZip(f.Name) {
			continue
		}
		relative := f.Name
		if root != "." {
			var inside bool
			if relative, inside = strings.CutPrefix(f.Name, root+"/"); !inside {
				continue
			}
		}
		if !f.Mode().IsRegular() {
			return nil, "", &InputError{fmt.Sprintf("「%s」はリンクなので読み込めません。中身のファイルを入れてください。", relative)}
		}
		if isSecretFile(path.Base(relative)) {
			d.Skipped = append(d.Skipped, relative)
			continue
		}
		content, err := readZipFile(f, maxExtensionBytes-total)
		if err != nil {
			return nil, "", err
		}
		total += len(content)
		if relative == skillFile {
			document = content
			continue
		}
		d.Files = append(d.Files, ExtensionFile{Path: relative, Size: len(content), Data: content, Executable: f.Mode()&0o111 != 0})
	}
	slices.SortFunc(d.Files, func(a, b ExtensionFile) int { return strings.Compare(a.Path, b.Path) })
	slices.Sort(d.Skipped)
	return document, name, checkFiles(d.Files, len(document))
}

// skillRoot は、最も浅いところにあるSKILL.mdのフォルダーを返す。
func skillRoot(files []*zip.File) (string, error) {
	var roots []string
	depth := func(dir string) int {
		if dir == "." {
			return 0
		}
		return strings.Count(dir, "/") + 1
	}
	for _, f := range files {
		if path.Base(f.Name) != skillFile || ignoredInZip(f.Name) {
			continue
		}
		dir := path.Dir(f.Name)
		if len(roots) > 0 && depth(dir) < depth(roots[0]) {
			roots = nil
		}
		if len(roots) == 0 || depth(dir) == depth(roots[0]) {
			roots = append(roots, dir)
		}
	}
	switch len(roots) {
	case 0:
		return "", &InputError{"zipの中にSKILL.mdがありません。スキルのフォルダーをまとめたzipを選んでください。"}
	case 1:
		return roots[0], nil
	default:
		return "", &InputError{"zipに複数のスキルが入っています。1つずつ登録してください。"}
	}
}

func ignoredInZip(name string) bool {
	return slices.ContainsFunc(strings.Split(name, "/"), func(part string) bool {
		return part == "__MACOSX" || part == ".DS_Store" || slices.Contains(homeIgnored, part)
	})
}

func readZipFile(f *zip.File, limit int) ([]byte, error) {
	r, err := f.Open()
	if err != nil {
		return nil, &InputError{fmt.Sprintf("「%s」を読めません。", f.Name)}
	}
	defer func() { _ = r.Close() }()
	content, err := io.ReadAll(io.LimitReader(r, int64(limit)+1)) // 書かれた大きさは信用しない
	if err != nil {
		return nil, &InputError{fmt.Sprintf("「%s」を読めません。", f.Name)}
	}
	if len(content) > limit {
		return nil, &InputError{fmt.Sprintf("合計%dMBまでにしてください。", maxExtensionBytes>>20)}
	}
	return content, nil
}
