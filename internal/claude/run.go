package claude

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

const (
	maxCodeRunes = 2000
	// StartStepID は、作業環境の起動を表す手順のID。
	StartStepID    = "start"
	startStepLabel = "作業環境を起動"
)

const systemPrompt = `ここは利用者のパソコンから隔離されたLinuxの中です。
- 作業は ` + guestWorkDir + ` で行い、利用者に渡すファイルもそこに置いてください。ほかの場所のファイルは、終了すると消えます。
- 利用者に見えるのは、最後の返答と、各コマンドの description です。どちらも利用者の言語で書き、description は「月ごとに集計する」のように短くしてください。
- リポジトリの変更は、ブランチを切ってコミットしてください。利用者の手元に取り込めるのは、コミットしたものだけです。
- リポジトリは会話ごとに分けたworktreeで、履歴とブランチはほかの会話と共有しています。local/ は利用者の手元のブランチです。頼まれない限り、ほかの会話のブランチは変えないでください。
- 接続が拒否されたら、利用者が許可しなかったということです。別の方法で進め、できなかったことを最後に伝えてください。`

// jobPrompt は、クラウドのジョブで動くときに付け足す指示。
//
// 作業環境のCPUの再現が遅く、画面の型チェックに約6分かかり、画面操作のテストは制限時間を超えて失敗する。
const jobPrompt = `
- この環境はクラウドにあり、CPUがとても遅いです。画面（Web）の型チェック・テスト・ビルドや、プロジェクト全体のビルドのような重い処理は実行せず、CIに任せてください。確かめるのは、変更に関係する小さなテストまでにし、実行しなかったものは最後に伝えてください。
- この環境は、しばらく使わないと消えます。次の作業に引き継ぐのは、リポジトリのブランチ、コミットしていない変更、` + guestWorkDir + ` のファイルだけです。.gitignore の対象、node_modules、100MBを超えるファイル、git stash は引き継ぎません。
- 利用者が結果を受け取れるのは、GitHubにpushしたものだけです。pushしていない変更があれば、最後に伝えてください。`

// StartStep は、作業環境を起動している間に見せる手順を返す。
func StartStep(status session.StepStatus) session.DelegationStep {
	return session.DelegationStep{ID: StartStepID, Label: startStepLabel, Status: status}
}

// TaskError は、利用者にそのまま見せられる失敗の理由。
type TaskError struct {
	Message string
}

func (e *TaskError) Error() string { return e.Message }

// Task はClaudeに任せる1回の作業。
type Task struct {
	SessionID string
	Prompt    string
	// Context は、コマンドを頼むときに、先に伝えておくこと。コマンドは発言の先頭にないと動かないため、
	// Promptには含めない。
	Context string
	Inputs  []Input
	// Resume は続きを頼むClaude Codeの会話のID。空なら新しい会話で始める。
	Resume   string
	Settings Settings
	// Repository は、作業場所に置くリポジトリ。
	Repository *session.CodeRepository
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
	// Repository は、作業した後のリポジトリの状態。
	Repository *session.DelegationRepository
	// Tree は、使った作業フォルダーの名前。次の作業でも同じものを使うために、会話に記録する。
	Tree string
}

// Run は作業が終わるまで待つ。emitは、1つずつ順に呼ばれる。
// 作業環境は残しておき、同じ会話の次の作業では起動を省く。
func (c *Client) Run(ctx context.Context, task Task, emit func(Event)) (result Result, err error) {
	l, err := c.acquire(task.SessionID)
	if err != nil {
		return Result{}, err
	}
	defer func() { c.release(task.SessionID, l) }()

	if err := c.Workspaces.Restore(ctx, task.SessionID); err != nil {
		return Result{}, err
	}
	hadFiles := c.Workspaces.Exists(task.SessionID)
	booting := false
	showBoot := func() {
		booting = true
		step := StartStep(session.StepRunning)
		emit(Event{Step: &step})
	}
	if l == nil {
		if warm := c.adopt(ctx, task.SessionID, task.Repository, showBoot); warm != nil {
			if err := c.assign(task.SessionID, warm); err != nil {
				return Result{}, err
			}
			l = warm
		}
	}
	workDir, before, err := c.Workspaces.prepare(task.SessionID, task.Inputs)
	if err != nil {
		return Result{}, err
	}
	if l == nil {
		if !booting {
			showBoot()
		}
		started, err := c.start(ctx, task.SessionID, workDir, treeOf(task.SessionID, task.Repository), task.Repository, task.Settings)
		if err != nil {
			return Result{}, err
		}
		if err := c.assign(task.SessionID, started); err != nil {
			return Result{}, err
		}
		l = started
		if task.Resume != "" {
			note := c.workspaceNote(hadFiles, task.Repository != nil)
			if CommandName(task.Prompt) != "" {
				task.Context = note + task.Context
			} else {
				task.Prompt = note + task.Prompt
			}
		}
	}
	stopKeeping := c.keepWork(task.SessionID, l)
	defer stopKeeping()
	l.gate.begin(ctx, task.Settings, task.Ask)
	reply, err := c.runTurn(ctx, l, task, func(e Event) {
		if booting {
			booting = false
			step := StartStep(session.StepDone)
			emit(Event{Step: &step})
		}
		emit(e)
	})
	result = Result{Reply: reply, Hosts: l.gate.end()}
	if l.vm.repo != nil && !l.broken {
		// 停止した後でも、そこまでのコミットは取り込めるようにする。
		inspectCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), interruptTimeout)
		repository, inspectErr := l.vm.repo.inspect(inspectCtx, l.vm, l.tree)
		cancel()
		if inspectErr != nil {
			slog.Warn("inspect repository", "error", inspectErr)
		}
		if repository != nil {
			repository.Importable = c.CanImport(task.SessionID, session.CodeRepository{Path: task.Repository.Path, Tree: l.tree})
		}
		c.repos.touch(*l.vm.repo, l.tree, repository)
		result.Repository, result.Tree = repository, l.tree
	}
	stopKeeping()
	files, listErr := c.Workspaces.changes(task.SessionID, before)
	result.Files = files
	return result, errors.Join(err, listErr)
}

func (c *Client) runTurn(ctx context.Context, l *live, task Task, emit func(Event)) (string, error) {
	if l.proc == nil || l.proc.sessionID != task.Resume {
		if err := c.transcripts.restore(ctx, task.Resume, l.dir()); err != nil {
			return "", err
		}
	}
	if err := l.ensureProcess(ctx, c.args(l, task.Settings), l.dir(), task.Resume, func(reported []reportedCommand) {
		c.saveCommands(task.Repository, reported)
	}); err != nil {
		return "", err
	}
	stop := func() {}
	defer func() { stop() }()
	return l.turn(ctx, task.Context, task.Prompt, func(e Event) {
		if e.ClaudeSessionID != "" {
			stop()
			stop = c.transcripts.keep(e.ClaudeSessionID)
		}
		emit(e)
	})
}

// treeOf は、会話の作業フォルダーの名前を返す。
func treeOf(sessionID string, r *session.CodeRepository) string {
	if r != nil && r.Tree != "" {
		return r.Tree
	}
	return sessionID
}

// dir は、Claude Codeを起動する場所。リポジトリの中なら、そのCLAUDE.mdや設定も読み込まれる。
func (l *live) dir() string {
	if l.vm.repo == nil {
		return guestWorkDir
	}
	return l.vm.repo.tree(l.tree)
}

// args は、設定に合わせたClaude Codeの起動の指定。
func (c *Client) args(l *live, settings Settings) []string {
	prompt := systemPrompt
	if c.transcripts != nil {
		prompt += jobPrompt
	}
	args := []string{
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--include-partial-messages", "--verbose",
		"--append-system-prompt", prompt,
		"--mcp-config", l.gate.gateway.config(),
		"--permission-mode", string(guestMode(settings.Mode)),
	}
	if settings.Mode.Asks() {
		args = append(args, "--permission-prompt-tool", "mcp__"+approvalServer+"__"+approvalTool)
	}
	if settings.Model != "" {
		args = append(args, "--model", settings.Model)
	}
	return args
}

// guestMode は、VMの中のClaude Codeに渡す権限モードを返す。
//
// 確認する設定では、許可を求める操作がすべて gateway.approve に届く。
func guestMode(m Mode) Mode {
	if m.Asks() {
		return ModeManual
	}
	return m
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
	// Response は、こちらから送った control_request への返事。
	Response struct {
		Response struct {
			Commands []reportedCommand `json:"commands"`
		} `json:"response"`
	} `json:"response"`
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
		return firstOf(in.Description, "コマンドを実行"), truncateRunes(in.Command, maxCodeRunes)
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
	if server, name, ok := cutMCPTool(tool); ok {
		return displayServer(server) + " を使う", name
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

func truncateRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit]) + "…"
}

func taskError(result streamLine) *TaskError {
	text := strings.ToLower(result.Result)
	switch {
	case strings.Contains(text, "/login") || strings.Contains(text, "authentication"):
		return &TaskError{Message: "Claudeへのログインが切れています。ログインし直してください。"}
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
