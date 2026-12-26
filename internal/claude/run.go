package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

const (
	maxEventBytes  = 32 << 20
	maxStderrBytes = 8 << 10
	maxCodeRunes   = 2000
	startStepID    = "start"
)

const systemPrompt = `ここは利用者のパソコンから隔離されたLinuxの中です。
- 作業は ` + guestWorkDir + ` で行い、利用者に渡すファイルもそこに置いてください。ほかの場所のファイルは、終了すると消えます。
- 利用者に見えるのは、最後の返答と、各コマンドの description です。どちらも利用者の言語で書き、description は「月ごとに集計する」のように短くしてください。
- 接続が拒否されたら、利用者が許可しなかったということです。別の方法で進め、できなかったことを最後に伝えてください。`

// TaskError は、利用者にそのまま見せられる失敗の理由。
type TaskError struct {
	Message string
	// NeedsLogin は、ログインし直せば続けられること。
	NeedsLogin bool
}

func (e *TaskError) Error() string { return e.Message }

// Task はClaudeに任せる1回の作業。
type Task struct {
	SessionID string
	Prompt    string
	Inputs    []Input
	// Resume は続きを頼むClaude Codeの会話のID。空なら新しい会話で始める。
	Resume   string
	Settings Settings
	// Ask は接続してよいかを利用者に尋ねる。ctxが終わったらfalseを返すこと。
	Ask func(ctx context.Context, group HostGroup) bool
}

// Event は作業の経過。1つの種類の項目だけが入る。
type Event struct {
	// Model と ClaudeSessionID は、作業が始まったときに入る。
	Model           string
	ClaudeSessionID string
	// Step は、増えたか状態の変わった手順。
	Step *session.DelegationStep
	// Text は返答の続き。
	Text string
}

// Result は作業の結果。失敗や停止のときも、そこまでの分が入る。
type Result struct {
	// Reply は最後の返答。
	Reply string
	Files []session.DelegationFile
	Hosts []string
}

// Run は作業が終わるまで待つ。emitは、1つずつ順に呼ばれる。
func (c *Client) Run(ctx context.Context, task Task, emit func(Event)) (result Result, err error) {
	c.mu.Lock()
	if c.running[task.SessionID] {
		c.mu.Unlock()
		return Result{}, ErrBusy
	}
	c.running[task.SessionID] = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.running, task.SessionID)
	}()

	workDir, before, err := c.Workspaces.prepare(task.SessionID, task.Inputs)
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g := newGate(ctx, task.Settings, task.Ask)
	g.dial = c.dial

	start := session.DelegationStep{ID: startStepID, Label: "作業環境を起動", Status: session.StepRunning}
	emit(Event{Step: &start})
	vm, err := c.startMachine(g, workDir)
	if err != nil {
		return Result{}, err
	}
	// Claude Codeだけを止めても、起動したコマンドが残って出力が終わらないため、VMごと止める。
	defer context.AfterFunc(ctx, func() { _ = vm.Close() })()
	result.Reply, err = c.runClaude(ctx, vm, task, func(e Event) {
		if e.ClaudeSessionID != "" {
			done := start
			done.Status = session.StepDone
			emit(Event{Step: &done})
		}
		emit(e)
	})
	if closeErr := vm.Close(); closeErr != nil {
		slog.Error("stop linux", "error", closeErr)
	}
	result.Hosts = g.contacted()
	files, listErr := c.Workspaces.changes(task.SessionID, before)
	result.Files = files
	return result, errors.Join(err, listErr)
}

func (c *Client) runClaude(ctx context.Context, vm *machine, task Task, emit func(Event)) (string, error) {
	args := []string{
		"-p", "--output-format", "stream-json", "--include-partial-messages", "--verbose",
		"--append-system-prompt", systemPrompt,
		"--permission-mode", string(guestMode(task.Settings.Mode)),
	}
	if task.Settings.Model != "" {
		args = append(args, "--model", task.Settings.Model)
	}
	if task.Resume != "" {
		args = append(args, "--resume", task.Resume)
	}
	cmd := vm.Command(vm.claude, args...)
	cmd.Stdin = strings.NewReader(task.Prompt)
	stderr := &tail{limit: maxStderrBytes}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(ctx); err != nil {
		return "", fmt.Errorf("start claude: %w", err)
	}
	reply, readErr := readEvents(stdout, emit)
	waitErr := cmd.Wait()
	if err := ctx.Err(); err != nil {
		return reply, err
	}
	if taskErr, ok := errors.AsType[*TaskError](readErr); ok {
		if taskErr.NeedsLogin {
			c.mu.Lock()
			c.account = nil
			c.mu.Unlock()
		}
		return reply, taskErr
	}
	if err := errors.Join(readErr, waitErr); err != nil {
		return reply, fmt.Errorf("run claude: %w: %s", err, stderr)
	}
	return reply, nil
}

// guestMode は、VMの中のClaude Codeに渡す権限モードを返す。
//
// 確認する設定でも、コマンド1つずつの確認はさせない。VMの中では利用者のファイルに触れられず、
// 外への接続はgateが尋ねるため。
func guestMode(m Mode) Mode {
	if m == ModeAuto {
		return ModeAuto
	}
	return ModeBypass
}

// readEvents は、Claude Codeの出力を1行ずつ読み、最後の返答を返す。
// https://code.claude.com/docs/en/headless
func readEvents(r io.Reader, emit func(Event)) (reply string, err error) {
	p := &parser{emit: emit, steps: map[string]session.DelegationStep{}}
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, maxEventBytes)
	for lines.Scan() {
		var line streamLine
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			slog.Warn("skip unreadable claude output", "error", err)
			continue
		}
		p.handle(line)
	}
	if err := lines.Err(); err != nil {
		return "", fmt.Errorf("read claude output: %w", err)
	}
	if p.result == nil {
		return "", errors.New("claude ended without a result")
	}
	if p.result.IsError {
		return "", taskError(*p.result)
	}
	return p.result.Result, nil
}

type streamLine struct {
	Type            string `json:"type"`
	Subtype         string `json:"subtype"`
	Model           string `json:"model"`
	SessionID       string `json:"session_id"`
	ParentToolUseID string `json:"parent_tool_use_id"`
	Message         struct {
		// Content は文字列のこともある。その場合は使わない。
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Event struct {
		Type         string       `json:"type"`
		ContentBlock contentBlock `json:"content_block"`
		Delta        struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	} `json:"event"`
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
}

type contentBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
}

type parser struct {
	emit    func(Event)
	steps   map[string]session.DelegationStep
	result  *streamLine
	started bool
	hasText bool // 直前の手順の後に、返答が始まっている
}

func (p *parser) handle(line streamLine) {
	if line.ParentToolUseID != "" {
		return // 下請けのエージェントの経過は、呼び出した手順の中に含まれる
	}
	switch line.Type {
	case "system":
		if line.Subtype == "init" && !p.started {
			p.started = true
			p.emit(Event{Model: DisplayModel(line.Model), ClaudeSessionID: line.SessionID})
		}
	case "stream_event":
		switch {
		case line.Event.Type == "content_block_start" && line.Event.ContentBlock.Type == "text" && p.hasText:
			p.emit(Event{Text: "\n\n"})
		case line.Event.Type == "content_block_delta" && line.Event.Delta.Type == "text_delta":
			p.hasText = true
			p.emit(Event{Text: line.Event.Delta.Text})
		}
	case "assistant", "user":
		var blocks []contentBlock
		if json.Unmarshal(line.Message.Content, &blocks) != nil {
			return
		}
		for _, block := range blocks {
			p.block(block)
		}
	case "result":
		p.result = &line
	}
}

func (p *parser) block(block contentBlock) {
	switch block.Type {
	case "tool_use":
		label, code := describe(block.Name, block.Input)
		if label == "" {
			return
		}
		p.hasText = false
		step := session.DelegationStep{ID: block.ID, Label: label, Code: code, Status: session.StepRunning}
		p.steps[block.ID] = step
		p.emit(Event{Step: &step})
	case "tool_result":
		step, ok := p.steps[block.ToolUseID]
		if !ok {
			return
		}
		step.Status = session.StepDone
		if block.IsError {
			step.Status = session.StepFailed
		}
		p.emit(Event{Step: &step})
	}
}

// describe は、道具の呼び出しを利用者に見せる言葉にする。見せる必要がなければ空を返す。
func describe(tool string, input json.RawMessage) (label, code string) {
	var in struct {
		Command     string `json:"command"`
		Description string `json:"description"`
		FilePath    string `json:"file_path"`
		Pattern     string `json:"pattern"`
		URL         string `json:"url"`
		Query       string `json:"query"`
	}
	_ = json.Unmarshal(input, &in) // 知らない形の入力でも、道具の名前は見せられる
	file := path.Base(in.FilePath)
	switch tool {
	case "Bash":
		return firstOf(in.Description, "コマンドを実行"), truncate(in.Command)
	case "Read":
		return file + " を読む", in.FilePath
	case "Write", "Edit", "NotebookEdit":
		return file + " を書く", in.FilePath
	case "Glob", "Grep":
		return "ファイルを探す", in.Pattern
	case "WebFetch":
		return "Webページを読む", in.URL
	case "WebSearch":
		return "Webを検索", in.Query
	case "Agent", "Task":
		return firstOf(in.Description, "作業を分担"), ""
	case "TodoWrite", "TaskCreate", "TaskUpdate", "TaskList", "TaskGet", "ToolSearch":
		return "", ""
	}
	if server, name, ok := strings.Cut(strings.TrimPrefix(tool, "mcp__"), "__"); ok {
		server = strings.ReplaceAll(strings.TrimPrefix(server, "claude_ai_"), "_", " ")
		return server + " を使う", name
	}
	return tool, ""
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func truncate(s string) string {
	if utf8.RuneCountInString(s) <= maxCodeRunes {
		return s
	}
	return string([]rune(s)[:maxCodeRunes]) + "…"
}

func taskError(result streamLine) *TaskError {
	text := strings.ToLower(result.Result)
	switch {
	case strings.Contains(text, "/login") || strings.Contains(text, "authentication"):
		return &TaskError{Message: "Claudeへのログインが切れています。ログインし直してください。", NeedsLogin: true}
	case strings.Contains(text, "enotfound") || strings.Contains(text, "can't reach") || strings.Contains(text, "connection error"):
		return &TaskError{Message: "Anthropicに接続できず、作業が途中で止まりました。"}
	case result.Result != "":
		return &TaskError{Message: "Claude Codeがエラーを返しました: " + result.Result}
	}
	return &TaskError{Message: "Claude Codeの作業が途中で終わりました（" + result.Subtype + "）。"}
}

var modelPattern = regexp.MustCompile(`^claude-([a-z]+)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$`)

// DisplayModel は「claude-opus-5-6」を「Opus 5.6」にする。知らない形ならそのまま返す。
func DisplayModel(id string) string {
	id, _, _ = strings.Cut(id, "[") // 「[1m]」などの指定を除く
	m := modelPattern.FindStringSubmatch(id)
	if m == nil {
		return id
	}
	name := strings.ToUpper(m[1][:1]) + m[1][1:] + " " + m[2]
	if m[3] != "" {
		name += "." + m[3]
	}
	return name
}

// tail は最後の数KBだけを残す。
type tail struct {
	limit int
	data  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if over := len(t.data) - t.limit; over > 0 {
		t.data = t.data[over:]
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.TrimSpace(string(t.data)) }
