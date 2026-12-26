package claude

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"
	"slices"
	"strings"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

const (
	commandsDir = ".go-llama-chat/commands/"
	// maxCommandDescription は、一覧に見せる説明の長さ。スキルの説明には、数千文字のものもある。
	maxCommandDescription = 200
)

// Command は、Claude Codeのスラッシュコマンド。スキルとプラグインのコマンドも含む。
type Command struct {
	// Name は、先頭の「/」を除いた名前。
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	ArgumentHint string   `json:"argumentHint,omitempty"`
	Aliases      []string `json:"aliases,omitempty"`
}

// CommandList は、使えるコマンドの一覧。
type CommandList struct {
	Commands []Command `json:"commands"`
	// Ready がfalseなら、このリポジトリではまだ確かめておらず、リポジトリのコマンドを含まない。
	Ready bool `json:"ready"`
}

// reportedCommand は、Claude Codeが答えるコマンド。
type reportedCommand struct {
	Command
	Builtin bool `json:"builtin"`
	// DescriptionEnding は、説明の末尾に付く「 (user)」などの出どころ。
	DescriptionEnding string `json:"descriptionEnding"`
}

var commandPattern = regexp.MustCompile(`^/([^\s/]+)(?:\s|$)`)

// CommandName は、スラッシュコマンドで始まる発言から、コマンドの名前を取り出す。なければ空を返す。
// 「/work/data.csv」のようなパスは含めない。
func CommandName(text string) string {
	if m := commandPattern.FindStringSubmatch(strings.TrimSpace(text)); m != nil {
		return m[1]
	}
	return ""
}

const newSessionHint = "このアプリでは使えません。新しく始めるには、サイドバーから新しい会話を作ってください。"

// unsupportedCommands は、動かすと会話や設定とずれてしまう組み込みのコマンドと、代わりの方法。
var unsupportedCommands = map[string]string{
	"clear": newSessionHint,
	"reset": newSessionHint,
	"new":   newSessionHint,
	"model": "このアプリでは使えません。モデルは、設定の「Claudeへの委任」で選べます。",
	"loop":  "このアプリでは使えません。返答した後に、自動で動き続けることはできません。",
}

// hiddenCommands は、一覧に出さない組み込みのコマンド。
// 端末の見た目や、作業環境を止めると消える設定を変えるもので、ここで動かしても役に立たない。
var hiddenCommands = []string{
	"advisor", "agents", "auto-mode-setup", "autocompact", "color", "config", "effort", "extra-usage", "fast", "focus",
	"heapdump", "import", "mcp", "output-style", "reload-plugins", "reload-skills", "rename", "update-config",
	"usage-credits", "workflow-launch-exec",
}

// usableCommands は、このアプリで使えるものを選び、名前順に並べる。
func usableCommands(reported []reportedCommand) []Command {
	commands := []Command{}
	for _, r := range reported {
		_, unsupported := unsupportedCommands[r.Name]
		if r.Name == "" || r.Builtin && (unsupported || strings.HasPrefix(r.Name, "__") || slices.Contains(hiddenCommands, r.Name)) {
			continue
		}
		command := r.Command
		command.Description = truncateRunes(strings.TrimSpace(strings.TrimSuffix(r.Description, r.DescriptionEnding)), maxCommandDescription)
		commands = append(commands, command)
	}
	slices.SortFunc(commands, func(a, b Command) int { return strings.Compare(a.Name, b.Name) })
	return commands
}

// commandsName は、一覧の保存先。使えるコマンドは、リポジトリによって変わる。
func commandsName(r *session.CodeRepository) string {
	if r == nil {
		return commandsDir + "default.json"
	}
	sum := sha256.Sum256([]byte(r.Path + "\x00" + r.GitHub))
	return commandsDir + hex.EncodeToString(sum[:16]) + ".json"
}

// saveCommands は、Claude Codeが答えた一覧を残す。作業環境が別のマシンにあっても、画面から見られるようにする。
func (c *Client) saveCommands(r *session.CodeRepository, reported []reportedCommand) {
	ctx := context.Background()
	data, err := json.Marshal(usableCommands(reported))
	if err != nil {
		slog.Warn("encode claude commands", "error", err)
		return
	}
	if old, err := c.data.Read(ctx, commandsName(r)); err == nil && bytes.Equal(old, data) {
		return // 起動するたびに書き込まない
	}
	err = c.data.Replace(ctx, commandsName(r), bytes.NewReader(data))
	if err != nil {
		slog.Warn("save claude commands", "error", err)
	}
}

func (c *Client) readCommands(ctx context.Context, r *session.CodeRepository) ([]Command, error) {
	data, err := c.data.Read(ctx, commandsName(r))
	if err != nil {
		return nil, err
	}
	commands := []Command{}
	if err := json.Unmarshal(data, &commands); err != nil {
		return nil, fmt.Errorf("decode claude commands: %w", err)
	}
	return commands, nil
}

// Commands は、最後にClaude Codeを起動したときに使えたコマンドを返す。作業環境は起動しない。
// リポジトリでまだ起動していなければ、リポジトリを選ばないときのものを返す。
func (c *Client) Commands(ctx context.Context, r *session.CodeRepository) (CommandList, error) {
	commands, err := c.readCommands(ctx, r)
	if err == nil {
		return CommandList{Commands: commands, Ready: true}, nil
	}
	if errors.Is(err, fs.ErrNotExist) && r != nil {
		commands, err = c.readCommands(ctx, nil)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return CommandList{}, err
	}
	if commands == nil {
		commands = []Command{}
	}
	return CommandList{Commands: commands}, nil
}

// CheckCommand は、発言がこのアプリで使えないコマンドなら、代わりの方法を伝える TaskError を返す。
// 利用者が同じ名前で作ったコマンドは使える。
func (c *Client) CheckCommand(ctx context.Context, r *session.CodeRepository, text string) error {
	name := CommandName(text)
	hint, unsupported := unsupportedCommands[name]
	if !unsupported {
		return nil
	}
	list, err := c.Commands(ctx, r)
	if err != nil {
		slog.Warn("read claude commands", "error", err)
	}
	if slices.ContainsFunc(list.Commands, func(command Command) bool { return command.Name == name }) {
		return nil
	}
	return &TaskError{Message: "「/" + name + "」は、" + hint}
}
