package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/claude"
	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// fakeDelegate は、VMを起動せずに作業を再現する。設定・記録・作業場所は本物を使う。
type fakeDelegate struct {
	*claude.Client
	ready bool
	// run は作業の中身。省略すると、すぐに「できました」と答える。
	run func(ctx context.Context, task claude.Task, emit func(claude.Event)) (claude.Result, error)

	mu    sync.Mutex
	tasks []claude.Task
	warms []string
}

const localRepository = "/repos/app"

func (d *fakeDelegate) Warm(_ context.Context, sessionID, resume string, r *session.CodeRepository) error {
	path := ""
	if r != nil {
		path = r.Path
	}
	d.warms = append(d.warms, sessionID+"|"+resume+"|"+path)
	return nil
}

func (d *fakeDelegate) Repositories() []claude.LocalRepository {
	return []claude.LocalRepository{{Path: localRepository, Name: "app"}}
}

func (d *fakeDelegate) ValidateRepository(r session.CodeRepository) error {
	if r.Path != localRepository {
		return claude.ErrRepository
	}
	return nil
}

func (d *fakeDelegate) CanImport(_ string, r session.CodeRepository) bool { return r.Tree == "tree-1" }

func (d *fakeDelegate) ImportBranches(_ context.Context, _ string, r session.CodeRepository) ([]string, error) {
	return []string{"claude/feature/x"}, d.ValidateRepository(r)
}

func newFakeDelegate(t *testing.T, vault string) *fakeDelegate {
	t.Helper()
	client, err := claude.New(claude.Config{Data: storage.NewDir(vault), ConfigDir: t.TempDir(), DataDir: t.TempDir(), CacheDir: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, client.Close()) })
	return &fakeDelegate{Client: client, ready: true}
}

func (d *fakeDelegate) Status(context.Context) (claude.Status, error) {
	settings, err := d.Settings.Get()
	s := claude.Status{Environment: claude.EnvironmentStatus{State: claude.EnvironmentEmpty}, Settings: settings}
	if d.ready {
		s.Environment.State, s.Account.LoggedIn = claude.EnvironmentReady, true
	}
	return s, err
}

func (d *fakeDelegate) Login(_ context.Context, method claude.LoginMethod) (string, error) {
	if !d.ready {
		return "", claude.ErrNotReady
	}
	return "https://claude.com/login?method=" + string(method), nil
}

func (d *fakeDelegate) SubmitLoginCode(_ context.Context, code string) error {
	return map[string]error{
		"good#state": nil, "good": claude.ErrInvalidLoginCode, "late#state": claude.ErrNotLoggingIn, "wrong#state": claude.ErrLoginRejected,
	}[code]
}

func (d *fakeDelegate) Run(ctx context.Context, task claude.Task, emit func(claude.Event)) (claude.Result, error) {
	d.mu.Lock()
	d.tasks = append(d.tasks, task)
	d.mu.Unlock()
	emit(claude.Event{Model: "Opus 5.6", ClaudeSessionID: "claude-1"})
	if d.run != nil {
		return d.run(ctx, task, emit)
	}
	return claude.Result{Reply: "できました"}, nil
}

func (f fixture) setMode(t *testing.T, mode claude.Mode) {
	t.Helper()
	_, err := f.delegate.Settings.Update(func(s *claude.Settings) { s.Mode = mode })
	require.NoError(t, err)
}

func chatTo(target, id, text string) string {
	var body map[string]any
	_ = json.Unmarshal([]byte(chatBody(id, text)), &body)
	body["target"] = target
	b, _ := json.Marshal(body)
	return string(b)
}

// lastMessage は、ストリームの最後に届いた発言を返す。
func lastMessage(t *testing.T, body string) session.Message {
	t.Helper()
	var last struct{ Data session.Message }
	for _, e := range events(t, body) {
		if strings.HasPrefix(e, `{"type":"data-message"`) {
			last.Data = session.Message{}
			require.NoError(t, json.Unmarshal([]byte(e), &last))
		}
	}
	return last.Data
}

func (f fixture) saved(t *testing.T, id string) *session.Session {
	t.Helper()
	s, err := f.repo.Get(t.Context(), id)
	require.NoError(t, err)
	return s
}

const work = "素数を求めてファイルに保存して"

func TestChat_DecidesWhoAnswers(t *testing.T) {
	tests := []struct {
		name, target, text string
		yes, ready         bool
		mode               claude.Mode
		noSuggest          bool
		want               session.DelegationStatus // 空なら手元のモデルが答える
	}{
		{"正常系: 確認する設定では提案する", "auto", work, true, true, claude.ModeManual, false, session.DelegationProposed},
		{"正常系: autoでは確認せずに任せる", "auto", work, true, true, claude.ModeAuto, false, session.DelegationDone},
		{"正常系: bypassPermissionsでは確認せずに任せる", "auto", work, true, true, claude.ModeBypass, false, session.DelegationDone},
		{"正常系: 手元のモデルが不要と判断した", "auto", work, false, true, claude.ModeAuto, false, ""},
		{"正常系: 普通の会話", "auto", "こんにちは", true, true, claude.ModeAuto, false, ""},
		{"正常系: 提案しない設定", "auto", work, true, true, claude.ModeAuto, true, ""},
		{"正常系: 準備ができていなければ、発言だけでは案内しない", "auto", work, true, false, claude.ModeAuto, false, ""},
		{"正常系: Claudeを指定すれば確認しない", "claude", "こんにちは", false, true, claude.ModeManual, true, session.DelegationDone},
		{"正常系: Claudeを指定したが、準備ができていない", "claude", "こんにちは", false, false, claude.ModeManual, false, session.DelegationSetup},
		{"正常系: 手元のモデルを指定した", "local", work, true, true, claude.ModeAuto, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, &fakeGenerator{tokens: []string{"手元の応答"}, yes: tt.yes})
			f.setMode(t, tt.mode)
			_, err := f.delegate.Settings.Update(func(s *claude.Settings) { s.Suggest = !tt.noSuggest })
			require.NoError(t, err)
			f.delegate.ready = tt.ready
			s := f.createSession(t)

			status, _, body := do(t, "POST", f.url+"/api/chat", chatTo(tt.target, s.ID, tt.text))

			require.Equal(t, 200, status)
			reply := f.saved(t, s.ID).Messages[1]
			if tt.want == "" {
				assert.Equal(t, "手元の応答", reply.Content)
				assert.Nil(t, reply.Delegation)
				return
			}
			require.NotNil(t, reply.Delegation)
			assert.Equal(t, tt.want, reply.Delegation.Status)
			assert.Equal(t, tt.target == "auto", reply.Delegation.Reason != "")
			assert.Equal(t, reply.ID, lastMessage(t, body).ID)
			assert.Contains(t, body, `"type":"finish"`)
		})
	}
}

func TestChat_WithoutLocalModel(t *testing.T) {
	tests := []struct {
		name, target string
		ready        bool
		want         session.DelegationStatus
	}{
		{"正常系: 宛先によらず、確認せずにClaudeが答える", "auto", true, session.DelegationDone},
		{"正常系: 手元のモデルを指定しても、Claudeが答える", "local", true, session.DelegationDone},
		{"正常系: 宛先がない", "", true, session.DelegationDone},
		{"正常系: 準備ができていなければ案内する", "auto", false, session.DelegationSetup},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.setMode(t, claude.ModeManual)
			_, err := f.delegate.Settings.Update(func(s *claude.Settings) { s.Suggest = false })
			require.NoError(t, err)
			f.delegate.ready = tt.ready
			s := f.createSession(t)

			status, _, body := do(t, "POST", f.url+"/api/chat", chatTo(tt.target, s.ID, "こんにちは"))

			require.Equal(t, 200, status)
			reply := lastMessage(t, body)
			require.NotNil(t, reply.Delegation)
			assert.Equal(t, tt.want, reply.Delegation.Status)
			assert.Empty(t, reply.Delegation.Reason)
			assert.Equal(t, tt.want, f.saved(t, s.ID).Messages[1].Delegation.Status)

			status, _, _ = do(t, "POST", f.url+"/api/sessions/"+s.ID+"/messages/"+reply.ID+"/delegation", `{"action":"decline"}`)
			assert.Equal(t, http.StatusConflict, status, "代わりに答えるモデルはない")
		})
	}

	t.Run("正常系: 宛先を選ばなくても、指定したリポジトリを使う", func(t *testing.T) {
		f := newFixture(t, nil)
		s := f.createSession(t)
		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(chatTo("auto", s.ID, "直して")), &body))
		body["repository"] = map[string]string{"path": localRepository}
		b, err := json.Marshal(body)
		require.NoError(t, err)
		status, _, _ := do(t, "POST", f.url+"/api/chat", string(b))
		require.Equal(t, 200, status)
		require.Len(t, f.delegate.tasks, 1)
		assert.Equal(t, localRepository, f.delegate.tasks[0].Repository.Path)
	})
}

// propose は、添付付きの発言を送って提案を受け取る。
func (f fixture) propose(t *testing.T) (conversation *session.Session, reply session.Message, attachment string) {
	t.Helper()
	f.setMode(t, claude.ModeManual)
	s := f.createSession(t)
	do(t, "POST", f.url+"/api/chat", chatTo("local", s.ID, "前の質問"))
	_, _, body := do(t, "POST", f.url+"/api/sessions/"+s.ID+"/attachments?name=data.csv", "a,b")
	var uploaded struct{ ID string }
	require.NoError(t, json.Unmarshal([]byte(body), &uploaded))
	request, err := json.Marshal(map[string]any{"id": s.ID, "target": "auto", "messages": []any{map[string]any{
		"role": "user", "parts": []any{
			map[string]any{"type": "text", "text": "集計して"},
			map[string]any{"type": "file", "filename": "data.csv", "mediaType": "text/csv", "url": "/api/sessions/" + s.ID + "/attachments/" + uploaded.ID},
		},
	}}})
	require.NoError(t, err)
	_, _, body = do(t, "POST", f.url+"/api/chat", string(request))
	reply = lastMessage(t, body)
	require.Equal(t, session.DelegationProposed, reply.Delegation.Status)
	return s, reply, uploaded.ID
}

func (f fixture) answer(t *testing.T, sessionID, messageID, body string) (int, string) {
	t.Helper()
	status, _, res := do(t, "POST", f.url+"/api/sessions/"+sessionID+"/messages/"+messageID+"/delegation", body)
	return status, res
}

func TestDelegation_SendsOnlyWhatWasAllowed(t *testing.T) {
	t.Run("正常系: 会話も添付も認めた", func(t *testing.T) {
		f := newFixture(t, &fakeGenerator{tokens: []string{"手元の応答"}})
		s, reply, attachment := f.propose(t)
		status, body := f.answer(t, s.ID, reply.ID, `{"action":"start","history":true,"attachments":["`+attachment+`"]}`)
		require.Equal(t, 200, status)

		got := lastMessage(t, body)
		assert.Equal(t, "できました", got.Content)
		assert.Equal(t, []string{"メッセージ", "これまでの会話", "data.csv"}, got.Delegation.Sent)
		task := f.delegate.tasks[0]
		for _, want := range []string{"前の質問", "手元の応答", "data.csv", "集計して"} {
			assert.Contains(t, task.Prompt, want)
		}
		require.Len(t, task.Inputs, 1)
		content, err := task.Inputs[0].Open()
		require.NoError(t, err)
		defer func() { _ = content.Close() }()
		data, err := io.ReadAll(content)
		require.NoError(t, err)
		assert.Equal(t, "a,b", string(data))
	})

	t.Run("正常系: このメッセージだけを認めた", func(t *testing.T) {
		f := newFixture(t, &fakeGenerator{tokens: []string{"手元の応答"}})
		s, reply, _ := f.propose(t)
		_, body := f.answer(t, s.ID, reply.ID, `{"action":"start"}`)
		assert.Equal(t, []string{"メッセージ"}, lastMessage(t, body).Delegation.Sent)
		task := f.delegate.tasks[0]
		assert.Equal(t, "集計して", task.Prompt)
		assert.Empty(t, task.Inputs)
	})

	t.Run("正常系: 断ると、手元のモデルが同じ場所で答える", func(t *testing.T) {
		f := newFixture(t, &fakeGenerator{tokens: []string{"手元の応答"}})
		s, reply, _ := f.propose(t)
		status, _ := f.answer(t, s.ID, reply.ID, `{"action":"decline"}`)
		require.Equal(t, 200, status)
		messages := f.saved(t, s.ID).Messages
		require.Len(t, messages, 4)
		assert.Equal(t, reply.ID, messages[3].ID)
		assert.Equal(t, "手元の応答", messages[3].Content)
		assert.Nil(t, messages[3].Delegation)
		assert.Empty(t, f.delegate.tasks)

		status, _ = f.answer(t, s.ID, reply.ID, `{"action":"start"}`)
		assert.Equal(t, 409, status, "答えた後に、もう一度始められないこと")
	})

	t.Run("異常系: 続きを話した後は始められない", func(t *testing.T) {
		f := newFixture(t, &fakeGenerator{tokens: []string{"手元の応答"}})
		s, reply, _ := f.propose(t)
		do(t, "POST", f.url+"/api/chat", chatTo("local", s.ID, "やっぱりいい"))
		for _, m := range f.gen.received {
			assert.NotEmpty(t, m.Content, "答えていない提案を、手元のモデルに渡さないこと")
		}
		status, _ := f.answer(t, s.ID, reply.ID, `{"action":"start"}`)
		assert.Equal(t, 409, status)
	})
}

func TestDelegation_ContinuesTheSameClaudeSession(t *testing.T) {
	f := newFixture(t, &fakeGenerator{tokens: []string{"手元の応答"}})
	s := f.createSession(t)
	do(t, "POST", f.url+"/api/chat", chatTo("claude", s.ID, "一つ目"))
	do(t, "POST", f.url+"/api/chat", chatTo("local", s.ID, "間の質問"))
	do(t, "POST", f.url+"/api/chat", chatTo("claude", s.ID, "二つ目"))

	require.Len(t, f.delegate.tasks, 2)
	assert.Empty(t, f.delegate.tasks[0].Resume)
	assert.Equal(t, "claude-1", f.delegate.tasks[1].Resume)
	assert.Contains(t, f.delegate.tasks[1].Prompt, "間の質問")
	assert.NotContains(t, f.delegate.tasks[1].Prompt, "一つ目", "すでに送った会話は送り直さないこと")
}

// readUntil は、条件に合う発言が届くまでストリームを読む。
func readUntil(t *testing.T, stream *bufio.Scanner, ok func(session.Message) bool) session.Message {
	t.Helper()
	for stream.Scan() {
		data, isData := strings.CutPrefix(stream.Text(), "data: ")
		if !isData || !strings.HasPrefix(data, `{"type":"data-message"`) {
			continue
		}
		var part struct{ Data session.Message }
		require.NoError(t, json.Unmarshal([]byte(data), &part))
		if ok(part.Data) {
			return part.Data
		}
	}
	require.FailNow(t, "stream ended", "%v", stream.Err())
	return session.Message{}
}

func TestDelegation_AsksForAccess(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	f.delegate.run = func(ctx context.Context, task claude.Task, emit func(claude.Event)) (claude.Result, error) {
		emit(claude.Event{Step: &session.DelegationStep{ID: "t1", Label: "入れる", Status: session.StepRunning}})
		var answers sync.WaitGroup
		results := make([]bool, 2)
		for i, host := range []string{"pypi.org", "example.com"} {
			answers.Go(func() { results[i] = task.Ask(ctx, claude.GroupOf(host)) })
		}
		answers.Wait()
		emit(claude.Event{Text: "途中のことば"})
		emit(claude.Event{Step: &session.DelegationStep{ID: "t2", Label: "書く", Status: session.StepRunning}})
		return claude.Result{Reply: map[bool]string{true: "両方", false: "片方"}[results[0] && results[1]], Hosts: []string{"pypi.org"}}, nil
	}
	s := f.createSession(t)
	req, err := http.NewRequestWithContext(t.Context(), "POST", f.url+"/api/chat", strings.NewReader(chatTo("claude", s.ID, "やって")))
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	stream := bufio.NewScanner(res.Body)

	// 同時に求められても1つずつ尋ねる。PyPIだけを許可し、覚えさせる。
	seen := map[string]bool{}
	for range 2 {
		waiting := readUntil(t, stream, func(m session.Message) bool {
			return m.Delegation.Status == session.DelegationWaiting && !seen[m.Delegation.Access.ID]
		})
		access := waiting.Delegation.Access
		seen[access.ID] = true
		body := `{"allow":false,"remember":true}`
		if access.Label == "Pythonパッケージの配布元" {
			assert.Equal(t, []string{"pypi.org", "files.pythonhosted.org"}, access.Hosts)
			body = `{"allow":true,"remember":true}`
		}
		status, _, _ := do(t, "POST", f.url+"/api/sessions/"+s.ID+"/access/"+access.ID, body)
		assert.Equal(t, 204, status)
		status, _, _ = do(t, "POST", f.url+"/api/sessions/"+s.ID+"/access/"+access.ID, body)
		assert.Equal(t, 404, status, "返事は一度だけ受け付けること")
	}
	done := readUntil(t, stream, func(m session.Message) bool { return m.Delegation.Status == session.DelegationDone })

	assert.Equal(t, "片方", done.Content)
	assert.Nil(t, done.Delegation.Access)
	assert.Equal(t, []session.DelegationStep{{ID: "t1", Label: "入れる", Status: session.StepDone}, {ID: "t2", Label: "書く", Status: session.StepDone}}, done.Delegation.Steps)
	settings, err := f.delegate.Settings.Get()
	require.NoError(t, err)
	assert.Equal(t, []string{"pypi"}, settings.AllowedHosts, "許可した相手だけを覚えること")

	_, _, body := do(t, "GET", f.url+"/api/delegations", "")
	var log []claude.LogEntry
	require.NoError(t, json.Unmarshal([]byte(body), &log))
	require.Len(t, log, 1)
	assert.Equal(t, s.ID, log[0].SessionID)
	assert.Equal(t, "やって", log[0].SessionTitle)
	assert.Equal(t, []string{"メッセージ"}, log[0].Sent)
	assert.Equal(t, "Opus 5.6", log[0].Model)
	assert.Equal(t, []string{"pypi.org"}, log[0].Hosts)
	assert.Equal(t, session.DelegationDone, log[0].Status)
}

// leave は、作業を頼み、始まったところで画面を閉じる。
func (f fixture) leave(t *testing.T, sessionID string, started <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", f.url+"/api/chat", strings.NewReader(chatTo("claude", sessionID, "やって")))
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	<-started
}

func TestDelegation_ContinuesAfterLeaving(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	started, proceed := make(chan struct{}, 1), make(chan struct{})
	f.delegate.run = func(ctx context.Context, _ claude.Task, emit func(claude.Event)) (claude.Result, error) {
		emit(claude.Event{Step: &session.DelegationStep{ID: "t1", Label: "書く", Status: session.StepRunning}})
		started <- struct{}{}
		select {
		case <-proceed:
		case <-ctx.Done():
			return claude.Result{}, ctx.Err()
		}
		emit(claude.Event{Text: "でき"})
		emit(claude.Event{Text: "ました"})
		return claude.Result{Reply: "できました"}, nil
	}
	s := f.createSession(t)
	f.leave(t, s.ID, started)

	_, _, body := do(t, "GET", f.url+"/api/sessions/"+s.ID, "")
	var reopened session.Session
	require.NoError(t, json.Unmarshal([]byte(body), &reopened))
	working := reopened.Messages[1]
	assert.Equal(t, session.DelegationRunning, working.Delegation.Status, "閉じても続いていること")
	assert.Len(t, working.Delegation.Steps, 1, "保存する前の経過も見えること")

	status, _, _ := do(t, "GET", f.url+"/api/sessions/"+s.ID+"/messages/unknown/stream", "")
	assert.Equal(t, 404, status)
	close(proceed)
	status, _, body = do(t, "GET", f.url+"/api/sessions/"+s.ID+"/messages/"+working.ID+"/stream", "")
	require.Equal(t, 200, status)
	assert.Equal(t, "できました", lastMessage(t, body).Content)
	assert.Equal(t, session.DelegationDone, f.saved(t, s.ID).Messages[1].Delegation.Status)
	_, _, body = do(t, "GET", f.url+"/api/sessions/"+s.ID+"/messages/"+working.ID+"/stream", "")
	assert.Equal(t, "できました", lastMessage(t, body).Content, "終わった後でも、結果を受け取れること")
}

func TestDelegation_StopFailAndResume(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	started := make(chan struct{}, 1)
	f.delegate.run = func(ctx context.Context, task claude.Task, emit func(claude.Event)) (claude.Result, error) {
		emit(claude.Event{Step: &session.DelegationStep{ID: "t1", Label: "書く", Status: session.StepRunning}})
		started <- struct{}{}
		// 許可を待っている間に止められる。
		assert.False(t, task.Ask(ctx, claude.GroupOf("example.com")))
		return claude.Result{Files: []session.DelegationFile{{Path: "a.txt", Size: 1}}}, ctx.Err()
	}
	s := f.createSession(t)
	f.leave(t, s.ID, started)
	for range 2 { // 止まるまでに何度押してもよい
		status, _, _ := do(t, "POST", f.url+"/api/sessions/"+s.ID+"/stop", "")
		assert.Equal(t, 202, status)
	}
	require.Eventually(t, func() bool {
		m := f.saved(t, s.ID).Messages
		return len(m) == 2 && m[1].Delegation.Status == session.DelegationStopped
	}, 2*time.Second, 5*time.Millisecond)
	stopped := f.saved(t, s.ID).Messages[1]
	assert.Equal(t, session.StepFailed, stopped.Delegation.Steps[0].Status)
	assert.Len(t, stopped.Delegation.Files, 1)

	f.delegate.run = func(context.Context, claude.Task, func(claude.Event)) (claude.Result, error) {
		return claude.Result{Files: []session.DelegationFile{{Path: "b.txt"}}}, &claude.TaskError{Message: "接続できません"}
	}
	status, body := f.answer(t, s.ID, stopped.ID, `{"action":"resume"}`)
	require.Equal(t, 200, status)
	failed := lastMessage(t, body)
	assert.Equal(t, session.DelegationFailed, failed.Delegation.Status)
	assert.Equal(t, "接続できません", failed.Delegation.Error)
	assert.Len(t, failed.Delegation.Files, 2, "再開する前に作ったファイルも残すこと")
	assert.Equal(t, "claude-1", f.delegate.tasks[1].Resume)
	assert.Contains(t, f.delegate.tasks[1].Prompt, "続き")

	f.delegate.run = nil
	_, body = f.answer(t, s.ID, stopped.ID, `{"action":"resume"}`)
	assert.Equal(t, session.DelegationDone, lastMessage(t, body).Delegation.Status)
	assert.Empty(t, lastMessage(t, body).Delegation.Error)
}

func TestDelegation_InterruptedByRestart(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	s := f.createSession(t)
	_, err := f.repo.Update(t.Context(), s.ID, func(s *session.Session) {
		s.Append(session.RoleUser, "やって", time.Now())
		m := session.NewMessage(session.RoleAssistant, "", time.Now())
		m.Delegation = &session.Delegation{ID: "dlg-1", Status: session.DelegationWaiting, Access: &session.AccessRequest{ID: "x"},
			Files: []session.DelegationFile{{Path: "a.txt"}}}
		s.Put(m, time.Now())
	})
	require.NoError(t, err)

	_, _, body := do(t, "GET", f.url+"/api/sessions/"+s.ID, "")

	var got session.Session
	require.NoError(t, json.Unmarshal([]byte(body), &got))
	d := got.Messages[1].Delegation
	assert.Equal(t, session.DelegationStopped, d.Status, "作業中のまま残さないこと")
	assert.Nil(t, d.Access)
	assert.True(t, d.Files[0].Expired)
}

func TestWorkspaceFiles(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	files := map[string]string{"report.md": "# 結果", "page.html": "<script>1</script>", "sub/graph.png": "png"}
	var workspace string
	f.delegate.run = func(context.Context, claude.Task, func(claude.Event)) (claude.Result, error) {
		var result claude.Result
		for name, content := range files {
			path := filepath.Join(workspace, name)
			assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			assert.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			result.Files = append(result.Files, session.DelegationFile{Path: name, Size: int64(len(content))})
		}
		return result, nil
	}
	s := f.createSession(t)
	workspace = f.delegate.Workspaces.Dir(s.ID)
	_, _, body := do(t, "POST", f.url+"/api/chat", chatTo("claude", s.ID, "レポートを書いて"))
	reply := lastMessage(t, body)

	base := f.url + "/api/sessions/" + s.ID
	tests := []struct {
		name, path, mediaType, disposition string
		want                               int
	}{
		{"正常系: 文書はその場で読める", "report.md", "text/plain; charset=utf-8", "inline", 200},
		{"正常系: 画像はその場で見られる", "sub/graph.png", "image/png", "inline", 200},
		{"正常系: HTMLはスクリプトを動かさずに保存させる", "page.html", "text/html; charset=utf-8", "attachment", 200},
		{"異常系: ないファイル", "none.txt", "application/json", "", 404},
		{"異常系: 作業場所の外", "..%2f..%2fetc%2fpasswd", "application/json", "", 404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, header, _ := do(t, "GET", base+"/files/"+tt.path, "")
			assert.Equal(t, tt.want, status)
			assert.Equal(t, tt.mediaType, header.Get("Content-Type"))
			assert.True(t, strings.HasPrefix(header.Get("Content-Disposition"), tt.disposition))
		})
	}

	status, _, body := do(t, "POST", base+"/messages/"+reply.ID+"/files", `{"paths":["report.md","unknown.txt"]}`)
	require.Equal(t, 200, status)
	assert.Contains(t, body, `"savedPath":"Claude/レポートを書いて/report.md"`)
	assert.Equal(t, 1, strings.Count(body, "savedPath"))
	content, err := os.ReadFile(filepath.Join(f.vault, "Claude", "レポートを書いて", "report.md"))
	require.NoError(t, err)
	assert.Equal(t, "# 結果", string(content))
	note, err := os.ReadFile(filepath.Join(f.vault, "chats", s.ID+".md"))
	require.NoError(t, err)
	assert.Contains(t, string(note), "[[Claude/レポートを書いて/report.md]]")
	assert.Contains(t, string(note), "Claudeが作業（Opus 5.6）")
}

func TestClaudeAPI(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})

	status, _, body := do(t, "PUT", f.url+"/api/claude/settings", `{"mode":"auto","suggest":false,"model":"opus","allowedHosts":["pypi","example.com"]}`)
	require.Equal(t, 200, status)
	assert.Contains(t, body, `"mode":"auto"`)
	assert.Contains(t, body, `"label":"Pythonパッケージの配布元"`)
	_, _, got := do(t, "GET", f.url+"/api/claude", "")
	assert.JSONEq(t, body, got)
	status, _, _ = do(t, "PUT", f.url+"/api/claude/settings", `{"mode":"unknown"}`)
	assert.Equal(t, 400, status)

	status, _, body = do(t, "POST", f.url+"/api/claude/login", `{"method":"claudeai"}`)
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"url":"https://claude.com/login?method=claudeai"}`, body)
	for _, tt := range []struct {
		name, body, want string
		status           int
	}{
		{"正常系: 完了した後の状況を返す", `{"code":"good#state"}`, `"loggedIn":true`, 200},
		{"異常系: 途中で切れたコード", `{"code":"good"}`, "すべてコピー", 400},
		{"異常系: ログインの途中ではない", `{"code":"late#state"}`, "もう一度ログイン", 409},
		{"異常系: 認められなかったコード", `{"code":"wrong#state"}`, "もう一度ログイン", 422},
		{"異常系: JSONではない", `code`, "invalid request body", 400},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, _, body := do(t, "POST", f.url+"/api/claude/login/code", tt.body)
			assert.Equal(t, tt.status, status)
			assert.Contains(t, body, tt.want)
		})
	}
	f.delegate.ready = false
	status, _, _ = do(t, "POST", f.url+"/api/claude/login", `{"method":"claudeai"}`)
	assert.Equal(t, 409, status)
}

func TestRepository(t *testing.T) {
	f := newFixture(t, &fakeGenerator{tokens: []string{"手元の応答"}})
	f.delegate.run = func(context.Context, claude.Task, func(claude.Event)) (claude.Result, error) {
		return claude.Result{Repository: &session.DelegationRepository{Name: "app", Branch: "feature/x", Commits: 1, Importable: true}, Tree: "tree-1"}, nil
	}
	withRepository := func(target, id, path string) string {
		var body map[string]any
		require.NoError(t, json.Unmarshal([]byte(chatTo(target, id, "直して")), &body))
		body["repository"] = map[string]string{"path": path}
		b, err := json.Marshal(body)
		require.NoError(t, err)
		return string(b)
	}
	_, _, body := do(t, "GET", f.url+"/api/repositories", "")
	assert.JSONEq(t, `[{"path":"/repos/app","name":"app"}]`, body)

	s := f.createSession(t)
	status, _, _ := do(t, "POST", f.url+"/api/chat", withRepository("claude", s.ID, "/etc"))
	assert.Equal(t, 400, status)
	assert.Empty(t, f.saved(t, s.ID).Messages)
	do(t, "POST", f.url+"/api/chat", withRepository("local", s.ID, localRepository))
	assert.Nil(t, f.saved(t, s.ID).Repository, "手元のモデルには関係しないこと")
	_, _, body = do(t, "POST", f.url+"/api/chat", withRepository("claude", s.ID, localRepository))
	reply := lastMessage(t, body)
	assert.Equal(t, "feature/x", reply.Delegation.Repository.Branch)
	do(t, "POST", f.url+"/api/chat", chatTo("claude", s.ID, "続き"))
	require.Len(t, f.delegate.tasks, 2)
	assert.Equal(t, &session.CodeRepository{Path: localRepository}, f.delegate.tasks[0].Repository)
	assert.Equal(t, &session.CodeRepository{Path: localRepository, Tree: "tree-1"}, f.delegate.tasks[1].Repository, "続きでも同じ作業フォルダーを使うこと")
	_, _, body = do(t, "GET", f.url+"/api/sessions/"+s.ID, "")
	assert.Equal(t, 2, strings.Count(body, `"importable":true`), "アプリを起動し直した後も、取り込めること")

	status, _, body = do(t, "POST", f.url+"/api/sessions/"+s.ID+"/messages/"+reply.ID+"/repository", "")
	require.Equal(t, 200, status)
	assert.Contains(t, body, `"imported":["claude/feature/x"]`)

	status, _, _ = do(t, "POST", f.url+"/api/claude/warm", `{"sessionId":"`+s.ID+`"}`)
	assert.Equal(t, 202, status)
	do(t, "POST", f.url+"/api/claude/warm", `{"repository":{"path":"/repos/app"}}`)
	status, _, _ = do(t, "POST", f.url+"/api/claude/warm", `{"repository":{"path":"/etc"}}`)
	assert.Equal(t, 400, status)
	assert.Equal(t, []string{s.ID + "|claude-1|/repos/app", "||/repos/app"}, f.delegate.warms)
}

func TestDelegation_Commands(t *testing.T) {
	t.Run("正常系: コマンドは、間の会話と分けて渡す", func(t *testing.T) {
		f := newFixture(t, &fakeGenerator{tokens: []string{"手元の応答"}})
		s := f.createSession(t)
		do(t, "POST", f.url+"/api/chat", chatTo("local", s.ID, "前の質問"))
		do(t, "POST", f.url+"/api/chat", chatTo("claude", s.ID, " /review 12"))

		require.Len(t, f.delegate.tasks, 1)
		assert.Equal(t, "/review 12", f.delegate.tasks[0].Prompt)
		assert.Contains(t, f.delegate.tasks[0].Context, "前の質問")
	})

	t.Run("正常系: 何も答えないコマンドは、実行したことを伝える", func(t *testing.T) {
		f := newFixture(t, &fakeGenerator{})
		f.delegate.run = func(context.Context, claude.Task, func(claude.Event)) (claude.Result, error) {
			return claude.Result{}, nil
		}
		s := f.createSession(t)
		_, _, body := do(t, "POST", f.url+"/api/chat", chatTo("claude", s.ID, "/compact"))
		assert.Equal(t, "`/compact` を実行しました。", lastMessage(t, body).Content)
	})

	t.Run("異常系: 使えないコマンドは、送らずに理由を伝える", func(t *testing.T) {
		f := newFixture(t, &fakeGenerator{})
		s := f.createSession(t)
		_, _, body := do(t, "POST", f.url+"/api/chat", chatTo("claude", s.ID, "/clear"))
		d := lastMessage(t, body).Delegation
		assert.Equal(t, session.DelegationFailed, d.Status)
		assert.Contains(t, d.Error, "新しい会話")
		assert.Empty(t, d.Sent)
		assert.Empty(t, f.delegate.tasks)
	})

	t.Run("正常系: 使えるコマンドの一覧を返す", func(t *testing.T) {
		f := newFixture(t, &fakeGenerator{})
		status, _, body := do(t, "GET", f.url+"/api/claude/commands?github=o-ga09/app", "")
		assert.Equal(t, 200, status)
		assert.JSONEq(t, `{"commands":[],"ready":false}`, body)
	})
}
