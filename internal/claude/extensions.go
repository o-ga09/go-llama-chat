package claude

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// extensionsDir は、画面から登録したものを、1つにつき1つのファイルで置く場所。
// 一括で写した設定とは別に持ち、写し直しても消えないようにする。
const extensionsDir = ".go-llama-chat/extensions"

const (
	maxExtensionBytes       = 5 << 20 // 指示とファイルの合計
	maxExtensionFiles       = 200
	maxExtensionName        = 64
	maxExtensionDescription = 1024
	skillFile               = "SKILL.md"
)

var (
	// ErrExtensionNotFound は、登録されていないことを表す。
	ErrExtensionNotFound = errors.New("extension not found")
	// ErrExtensionExists は、同じ名前のものを登録していることを表す。
	ErrExtensionExists = errors.New("extension already exists")
)

// InputError は、利用者が直せる入力の誤り。Messageは画面にそのまま見せる。
type InputError struct{ Message string }

func (e *InputError) Error() string { return e.Message }

// ExtensionKind は、画面から登録できるものの種類。
type ExtensionKind string

const (
	KindSkill   ExtensionKind = "skill"
	KindAgent   ExtensionKind = "agent"
	KindCommand ExtensionKind = "command"
)

const (
	skillsFolder   = "skills"
	agentsFolder   = "agents"
	commandsFolder = "commands"
)

// extensionFolders は、登録したものを置く、Claude Codeの設定のフォルダー。
var extensionFolders = []string{skillsFolder, agentsFolder, commandsFolder}

// Extension は、画面から登録したスキル、エージェント、コマンド。
type Extension struct {
	Kind        ExtensionKind `json:"kind"`
	Name        string        `json:"name"`
	Description string        `json:"description"`
	// Content は、Claudeへの指示。
	Content string `json:"content"`
	// Options は、ファイルの先頭に書く、名前と説明のほかの設定（YAML）。
	Options string `json:"options"`
	// Files は、スキルと一緒に使うファイル。
	Files []ExtensionFile `json:"files"`
}

// ExtensionFile は、スキルのフォルダーに置くファイル。
type ExtensionFile struct {
	Path       string `json:"path"`
	Size       int    `json:"size"`
	Executable bool   `json:"executable,omitempty"`
	// Data は、一覧では省く。更新するときに省くと、前の中身を使う。
	Data []byte `json:"data,omitempty"`
}

// CopiedExtension は、普段の設定から写したもの。
type CopiedExtension struct {
	Kind ExtensionKind `json:"kind"`
	Name string        `json:"name"`
	// Overridden は、登録したものと名前が重なるため、使わないこと。
	Overridden bool `json:"overridden,omitempty"`

	location string
}

// ExtensionList は、画面に見せる一覧。
type ExtensionList struct {
	Registered []Extension       `json:"registered"`
	Copied     []CopiedExtension `json:"copied"`
}

// location は、Claude Codeの設定の置き場所の中での、フォルダーかファイルの名前。
func (e Extension) location() string {
	switch e.Kind {
	case KindSkill:
		return path.Join(skillsFolder, e.Name)
	case KindAgent:
		return path.Join(agentsFolder, e.Name+".md")
	default:
		return path.Join(commandsFolder, e.Name+".md")
	}
}

func extensionName(kind ExtensionKind, name string) string {
	return path.Join(extensionsDir, string(kind), name+".json")
}

// sameName は、Claude Codeから見て名前が重なるかを返す。スキルとコマンドは、どちらも「/名前」で呼び出す。
func sameName(kindA ExtensionKind, a string, kindB ExtensionKind, b string) bool {
	return strings.EqualFold(a, b) && (kindA == KindAgent) == (kindB == KindAgent)
}

// overriding は、普段の設定から写すものと名前が重なる、登録したものを返す。
func overriding(registered []Extension, c CopiedExtension) *Extension {
	i := slices.IndexFunc(registered, func(e Extension) bool { return sameName(e.Kind, e.Name, c.Kind, c.Name) })
	if i < 0 {
		return nil
	}
	return &registered[i]
}

var extensionNamePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// normalize は、値を確かめ、保存する形にそろえる。
func (e *Extension) normalize() error {
	if !slices.Contains([]ExtensionKind{KindSkill, KindAgent, KindCommand}, e.Kind) {
		return &InputError{"種類を選んでください。"}
	}
	e.Description, e.Content = strings.TrimSpace(e.Description), strings.TrimSpace(e.Content)
	switch {
	case e.Name == "":
		return &InputError{"名前を入力してください。"}
	case !extensionNamePattern.MatchString(e.Name):
		return &InputError{"名前は、半角の英小文字、数字、ハイフンだけで入力してください。"}
	case len(e.Name) > maxExtensionName:
		return &InputError{fmt.Sprintf("名前は%d文字までにしてください。", maxExtensionName)}
	case e.Description == "":
		return &InputError{"説明を入力してください。"}
	case utf8.RuneCountInString(e.Description) > maxExtensionDescription:
		return &InputError{fmt.Sprintf("説明は%d文字までにしてください。", maxExtensionDescription)}
	case e.Content == "":
		return &InputError{"Claudeへの指示を入力してください。"}
	case e.Kind != KindSkill && len(e.Files) > 0:
		return &InputError{"ファイルを一緒に登録できるのは、スキルだけです。"}
	}
	options, err := parseOptions(e.Options)
	if err != nil {
		return err
	}
	if e.Options, err = options.encode(); err != nil {
		return err
	}
	if e.Files == nil {
		e.Files = []ExtensionFile{}
	}
	return checkFiles(e.Files, len(e.Content))
}

func checkFiles(files []ExtensionFile, total int) error {
	if len(files) > maxExtensionFiles {
		return &InputError{fmt.Sprintf("一緒に使うファイルは%d個までにしてください。", maxExtensionFiles)}
	}
	seen := map[string]bool{strings.ToLower(skillFile): true}
	for _, f := range files {
		// 大文字と小文字を区別しない環境でも、別のファイルになるようにする。
		lower := strings.ToLower(f.Path)
		if !fs.ValidPath(f.Path) || f.Path == "." || strings.ContainsFunc(f.Path, func(r rune) bool { return r == '\\' || unicode.IsControl(r) }) {
			return &InputError{fmt.Sprintf("「%s」は、ファイルの名前に使えません。", f.Path)}
		}
		if seen[lower] {
			return &InputError{fmt.Sprintf("「%s」が重なっています。", f.Path)}
		}
		seen[lower] = true
		total += len(f.Data)
	}
	for name := range seen {
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			if seen[dir] {
				return &InputError{fmt.Sprintf("「%s」が、ファイルとフォルダーの両方に使われています。", dir)}
			}
		}
	}
	if total > maxExtensionBytes {
		return &InputError{fmt.Sprintf("合計%dMBまでにしてください。", maxExtensionBytes>>20)}
	}
	return nil
}

// document は、Claude Codeが読むMarkdownにする。
func (e Extension) document() ([]byte, error) {
	fields := frontmatter{{"name", e.Name}, {"description", e.Description}}
	if e.Kind == KindCommand {
		fields = fields[1:] // コマンドの名前は、ファイルの名前で決まる
	}
	head, err := fields.encode()
	if err != nil {
		return nil, err
	}
	if e.Options != "" {
		head += "\n" + e.Options
	}
	return []byte("---\n" + head + "\n---\n\n" + e.Content + "\n"), nil
}

// place は、登録したものを設定の置き場所に置き、ほかのファイルが混ざっていれば消す。
func (s *homeSync) place(e Extension) error {
	document, err := e.document()
	if err != nil {
		return err
	}
	target := e.location()
	if e.Kind != KindSkill {
		return s.put(target, document, false)
	}
	kept := map[string]bool{path.Join(target, skillFile): true}
	errs := []error{s.put(path.Join(target, skillFile), document, false)}
	for _, f := range e.Files {
		name := path.Join(target, f.Path)
		kept[name] = true
		for dir := path.Dir(name); dir != target; dir = path.Dir(dir) {
			kept[dir] = true
		}
		errs = append(errs, s.put(name, f.Data, f.Executable))
	}
	return errors.Join(append(errs, s.removeOthers(target, kept))...)
}

func (s *homeSync) put(name string, data []byte, executable bool) error {
	mode := fs.FileMode(0o600)
	if executable {
		mode = 0o700
	}
	if info, err := s.root.Lstat(name); err == nil && info.Mode() == mode && info.Size() == int64(len(data)) {
		if old, err := s.root.ReadFile(name); err == nil && bytes.Equal(old, data) {
			return nil
		}
	}
	return s.write(name, bytes.NewReader(data), mode, time.Time{})
}

func (s *homeSync) removeOthers(folder string, kept map[string]bool) error {
	entries, err := s.readDir(folder)
	errs := []error{err}
	for _, e := range entries {
		name := path.Join(folder, e.Name())
		switch {
		case !kept[name]:
			errs = append(errs, s.root.RemoveAll(name))
		case e.IsDir():
			errs = append(errs, s.removeOthers(name, kept))
		}
	}
	return errors.Join(errs...)
}

// registered は、登録したものを名前順に返す。読めないものは飛ばす。
func (c *Client) registered(ctx context.Context) ([]Extension, error) {
	entries, err := c.data.Walk(ctx, extensionsDir)
	if err != nil {
		return nil, fmt.Errorf("list claude extensions: %w", err)
	}
	list := []Extension{}
	for _, entry := range entries {
		data, err := c.data.Read(ctx, entry.Name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read claude extension: %w", err)
		}
		var e Extension
		err = json.Unmarshal(data, &e)
		if err == nil {
			err = e.normalize()
		}
		if err != nil || entry.Name != extensionName(e.Kind, e.Name) {
			slog.Warn("skip unreadable claude extension", "name", entry.Name, "error", err)
			continue
		}
		list = append(list, e)
	}
	slices.SortFunc(list, func(a, b Extension) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(kindOrder(a.Kind), kindOrder(b.Kind)))
	})
	return list, nil
}

func kindOrder(kind ExtensionKind) int {
	return slices.Index([]ExtensionKind{KindSkill, KindAgent, KindCommand}, kind)
}

// Extensions は、登録したものと、普段の設定から写すものを返す。作業環境は起動しない。
func (c *Client) Extensions(ctx context.Context) (ExtensionList, error) {
	registered, err := c.registered(ctx)
	if err != nil {
		return ExtensionList{}, err
	}
	c.homeMu.Lock()
	if err := c.loadHome(); err != nil {
		slog.Warn("load claude settings", "error", err)
	}
	copied := findCopied(c.userDir)
	c.homeMu.Unlock()
	for i := range copied {
		copied[i].Overridden = overriding(registered, copied[i]) != nil
	}
	for i := range registered {
		for j := range registered[i].Files {
			registered[i].Files[j].Data = nil
		}
	}
	return ExtensionList{Registered: registered, Copied: copied}, nil
}

// CreateExtension は、新しく登録する。次に作業環境を起動したときから使われる。
func (c *Client) CreateExtension(ctx context.Context, e Extension) error {
	return c.saveExtension(ctx, "", e)
}

// UpdateExtension は、登録したものを変える。名前も変えられる。
func (c *Client) UpdateExtension(ctx context.Context, name string, e Extension) error {
	return c.saveExtension(ctx, name, e)
}

// saveExtension は、oldNameが空なら新しく登録し、あれば置き換える。
func (c *Client) saveExtension(ctx context.Context, oldName string, e Extension) error {
	c.extensionMu.Lock()
	defer c.extensionMu.Unlock()
	registered, err := c.registered(ctx)
	if err != nil {
		return err
	}
	var old Extension
	if oldName != "" {
		i := slices.IndexFunc(registered, func(r Extension) bool { return r.Kind == e.Kind && r.Name == oldName })
		if i < 0 {
			return ErrExtensionNotFound
		}
		old = registered[i]
		registered = slices.Delete(registered, i, i+1)
	}
	if err := e.fillFiles(old.Files); err != nil {
		return err
	}
	if err := e.normalize(); err != nil {
		return err
	}
	if slices.ContainsFunc(registered, func(r Extension) bool { return sameName(r.Kind, r.Name, e.Kind, e.Name) }) {
		return ErrExtensionExists
	}
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := c.data.Replace(ctx, extensionName(e.Kind, e.Name), bytes.NewReader(data)); err != nil {
		return fmt.Errorf("save claude extension: %w", err)
	}
	if oldName != "" && oldName != e.Name {
		if err := c.data.Remove(ctx, extensionName(e.Kind, oldName)); err != nil {
			return fmt.Errorf("remove renamed claude extension: %w", err)
		}
	}
	c.discardSpare()
	return nil
}

// fillFiles は、中身を省いたファイルに、前の中身を使う。
func (e *Extension) fillFiles(old []ExtensionFile) error {
	e.Files = slices.Clone(e.Files)
	for i, f := range e.Files {
		if f.Data == nil && f.Size > 0 {
			j := slices.IndexFunc(old, func(o ExtensionFile) bool { return o.Path == f.Path })
			if j < 0 {
				return &InputError{fmt.Sprintf("「%s」の中身がありません。もう一度読み込んでください。", f.Path)}
			}
			e.Files[i] = old[j]
		}
		e.Files[i].Size = len(e.Files[i].Data)
	}
	return nil
}

// DeleteExtension は、登録したものを消す。普段の設定に同じ名前のものがあれば、次の起動からそちらが使われる。
func (c *Client) DeleteExtension(ctx context.Context, kind ExtensionKind, name string) error {
	c.extensionMu.Lock()
	defer c.extensionMu.Unlock()
	registered, err := c.registered(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(registered, func(r Extension) bool { return r.Kind == kind && r.Name == name }) {
		return ErrExtensionNotFound
	}
	if err := c.data.Remove(ctx, extensionName(kind, name)); err != nil {
		return fmt.Errorf("remove claude extension: %w", err)
	}
	c.discardSpare()
	return nil
}

// discardSpare は、まだ使っていない作業環境を捨て、次の会話から登録したものを使えるようにする。
func (c *Client) discardSpare() {
	c.mu.Lock()
	w := c.warm
	c.warm = nil
	c.mu.Unlock()
	if w != nil {
		go c.discardWarm(w)
	}
}

// maxCopiedDepth は、普段の設定のフォルダーをたどる深さ。自分を含むフォルダーへのリンクで終わらなくなるのを防ぐ。
const maxCopiedDepth = 4

// findCopied は、普段の設定にあるスキル、エージェント、コマンドを名前順に返す。
func findCopied(source string) []CopiedExtension {
	found := []CopiedExtension{}
	if source == "" {
		return found
	}
	entries, _ := os.ReadDir(filepath.Join(source, skillsFolder)) // なければ空になる
	for _, e := range entries {
		if info, err := os.Stat(filepath.Join(source, skillsFolder, e.Name(), skillFile)); err == nil && info.Mode().IsRegular() {
			found = append(found, CopiedExtension{Kind: KindSkill, Name: e.Name(), location: path.Join(skillsFolder, e.Name())})
		}
	}
	for _, file := range markdownFiles(source, agentsFolder, maxCopiedDepth) {
		name := strings.TrimSuffix(path.Base(file), ".md")
		if data, err := os.ReadFile(filepath.Join(source, filepath.FromSlash(file))); err == nil {
			if d, err := parseDocument(string(data)); err == nil && d.name != "" {
				name = d.name // Claude Codeは、ファイルの名前ではなく中に書いた名前を使う
			}
		}
		found = append(found, CopiedExtension{Kind: KindAgent, Name: name, location: file})
	}
	for _, file := range markdownFiles(source, commandsFolder, maxCopiedDepth) {
		name := strings.TrimSuffix(strings.TrimPrefix(file, commandsFolder+"/"), ".md")
		found = append(found, CopiedExtension{Kind: KindCommand, Name: strings.ReplaceAll(name, "/", ":"), location: file})
	}
	slices.SortStableFunc(found, func(a, b CopiedExtension) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(kindOrder(a.Kind), kindOrder(b.Kind)))
	})
	return found
}

func markdownFiles(source, folder string, depth int) []string {
	if depth == 0 {
		return nil
	}
	entries, _ := os.ReadDir(filepath.Join(source, filepath.FromSlash(folder))) // なければ空になる
	var files []string
	for _, e := range entries {
		name := path.Join(folder, e.Name())
		info, err := os.Stat(filepath.Join(source, filepath.FromSlash(name))) // リンク先を見る
		switch {
		case err != nil || slices.Contains(homeIgnored, e.Name()) || isSecretFile(e.Name()):
		case info.IsDir():
			files = append(files, markdownFiles(source, name, depth-1)...)
		case info.Mode().IsRegular() && path.Ext(name) == ".md" && info.Size() <= maxHomeFile:
			files = append(files, name)
		}
	}
	return files
}
