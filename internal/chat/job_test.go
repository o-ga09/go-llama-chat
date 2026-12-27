package chat_test

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/chat"
	"github.com/o-ga09/go-llama-chat/internal/claude"
	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage"
	"github.com/o-ga09/go-llama-chat/internal/storage/storagetest"
)

var timing = chat.Timing{Poll: 20 * time.Millisecond, Heartbeat: 100 * time.Millisecond, Lost: 1500 * time.Millisecond, Boot: 5 * time.Second}

// fakeDelegate は、VMを起動せずに作業を再現する。設定・記録・作業場所は本物を使う。
type fakeDelegate struct {
	*claude.Client
	run func(ctx context.Context, task claude.Task, emit func(claude.Event)) (claude.Result, error)

	mu    sync.Mutex
	tasks []claude.Task
	warms []string
}

func (d *fakeDelegate) Status(context.Context) (claude.Status, error) {
	settings, err := d.Settings.Get()
	return claude.Status{
		Environment: claude.EnvironmentStatus{State: claude.EnvironmentReady}, Account: claude.Account{LoggedIn: true}, Settings: settings,
	}, err
}

func (d *fakeDelegate) CanResume(_ context.Context, id string) bool { return id != "" }

func (d *fakeDelegate) ValidateRepository(session.CodeRepository) error { return nil }

func (d *fakeDelegate) Warm(_ context.Context, sessionID, resume string, r *session.CodeRepository) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	name := ""
	if r != nil {
		name = r.GitHub
	}
	d.warms = append(d.warms, sessionID+"|"+resume+"|"+name)
	return nil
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

func (d *fakeDelegate) prompts() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var prompts []string
	for _, task := range d.tasks {
		prompts = append(prompts, task.Prompt)
	}
	return prompts
}

// cloud は、サービスとジョブが、保存先だけを共有する構成を再現する。
type cloud struct {
	t        *testing.T
	bucket   *storage.Bucket
	repo     session.Repository
	service  *chat.Chat
	client   *claude.Client // サービスの側
	delegate *fakeDelegate  // ジョブの側
	idle     time.Duration
	broken   atomic.Bool // ジョブを起動できない
	stuck    atomic.Bool // 起動を指示しても、ジョブが動き出さない

	jobs     sync.WaitGroup
	launches atomic.Int32
	mu       sync.Mutex
	kill     context.CancelFunc
}

func newCloud(t *testing.T) *cloud {
	b := storagetest.NewBucket(t)
	c := &cloud{t: t, bucket: b, repo: session.NewBucketRepository(b), idle: time.Minute}
	newClient := func() *claude.Client {
		client, err := claude.New(claude.Config{Data: b, ConfigDir: t.TempDir(), DataDir: t.TempDir(), CacheDir: t.TempDir()})
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, client.Close()) })
		return client
	}
	c.client, c.delegate = newClient(), &fakeDelegate{Client: newClient()}
	c.service = c.newService()
	t.Cleanup(func() {
		c.terminate()
		c.jobs.Wait()
	})
	return c
}

func (c *cloud) runner(d *fakeDelegate) chat.Runner {
	return chat.Runner{
		Sessions: c.repo, Attachments: session.NewBucketAttachmentStore(c.bucket), Delegate: d, Log: d.Log, Workspaces: d.Workspaces,
	}
}

func (c *cloud) newService() *chat.Chat {
	return chat.New(chat.Config{
		Runner: c.runner(&fakeDelegate{Client: c.client}), Settings: c.client.Settings,
		Worker: &chat.JobWorker{Sessions: c.repo, Log: c.client.Log, Data: c.bucket, Launch: c.launch, Timing: timing},
	})
}

func (c *cloud) launch(context.Context) error {
	if c.broken.Load() {
		return errors.New("no quota")
	}
	c.launches.Add(1)
	if c.stuck.Load() {
		return nil
	}
	c.startJob()
	return nil
}

func (c *cloud) startJob() {
	ctx, cancel := context.WithCancel(context.Background())
	c.mu.Lock()
	c.kill = cancel
	c.mu.Unlock()
	runner := c.runner(c.delegate)
	runner.StoreFiles = true
	job := chat.Job{Runner: runner, Data: c.bucket, Idle: c.idle, Timing: timing}
	c.jobs.Go(func() { assert.NoError(c.t, job.Run(ctx)) })
}

// terminate は、制限時間などでジョブが外から終わらせられるのを再現する。
func (c *cloud) terminate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.kill != nil {
		c.kill()
	}
}

func (c *cloud) session() string {
	s := session.New(time.Now())
	require.NoError(c.t, c.repo.Create(c.t.Context(), s))
	return s.ID
}

// output は、届いた経過を画面と同じように重ねる。
type output struct {
	mu      sync.Mutex
	message session.Message
	history []session.Message
}

func (o *output) Delta(text string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.message.Content += text
	o.history = append(o.history, o.message)
}

func (o *output) Message(m session.Message) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.message = m
	o.history = append(o.history, m)
}

func (o *output) latest() session.Message {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.message
}

func (o *output) has(ok func(d *session.Delegation) bool) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, m := range o.history {
		if ok(m.Delegation) {
			return true
		}
	}
	return false
}

// send は発言を送り、応答が終わるか、画面を閉じるまで経過を受け取る。
func (c *cloud) send(ctx context.Context, id, text string) *output {
	reply, err := c.service.Send(ctx, chat.Request{SessionID: id, Text: text})
	require.NoError(c.t, err)
	out := &output{}
	if err := reply(ctx, out); ctx.Err() == nil {
		require.NoError(c.t, err)
	}
	return out
}

// open は、作業を頼み、条件に合う経過が届くまで待つ。画面は開いたままにする。
func (c *cloud) open(id, text string, ok func(m session.Message) bool) (out *output, closed <-chan struct{}) {
	reply, err := c.service.Send(c.t.Context(), chat.Request{SessionID: id, Text: text})
	require.NoError(c.t, err)
	out = &output{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		assert.NoError(c.t, reply(c.t.Context(), out))
	}()
	require.Eventually(c.t, func() bool { return ok(out.latest()) }, 10*time.Second, 5*time.Millisecond)
	return out, done
}

func (c *cloud) last(id string) session.Message {
	s, err := c.service.Get(c.t.Context(), id)
	require.NoError(c.t, err)
	return s.Messages[len(s.Messages)-1]
}

func hasStep(id string) func(session.Message) bool {
	return func(m session.Message) bool {
		return m.Delegation != nil && len(m.Delegation.Steps) > 0 && m.Delegation.Steps[len(m.Delegation.Steps)-1].ID == id
	}
}

func step(id string) claude.Event {
	return claude.Event{Step: &session.DelegationStep{ID: id, Label: id, Status: session.StepRunning}}
}

// untilStopped は、止められるまで終わらない作業。
func untilStopped(ctx context.Context, _ claude.Task, emit func(claude.Event)) (claude.Result, error) {
	emit(step("t1"))
	<-ctx.Done()
	return claude.Result{}, ctx.Err()
}

func TestJob_RunsAndKeepsEnvironment(t *testing.T) {
	c := newCloud(t)
	c.delegate.run = func(_ context.Context, task claude.Task, emit func(claude.Event)) (claude.Result, error) {
		emit(step("t1"))
		time.Sleep(5 * timing.Poll)
		emit(claude.Event{Text: "途中"})
		time.Sleep(5 * timing.Poll)
		return claude.Result{Reply: task.Prompt + "の答え"}, nil
	}
	id := c.session()

	out := c.send(t.Context(), id, "一つ目")

	got := out.latest()
	assert.Equal(t, "一つ目の答え", got.Content)
	assert.Equal(t, session.DelegationDone, got.Delegation.Status)
	assert.Positive(t, got.Delegation.DurationMS)
	assert.Equal(t, []session.DelegationStep{{ID: "t1", Label: "t1", Status: session.StepDone}}, got.Delegation.Steps, "起動の手順を残さないこと")
	assert.True(t, out.has(func(d *session.Delegation) bool { return len(d.Steps) == 1 && d.Steps[0].ID == claude.StartStepID }), "起動中だと分かること")
	assert.True(t, out.has(func(d *session.Delegation) bool {
		return d.Status == session.DelegationRunning && len(d.Steps) == 1 && d.Steps[0].ID == "t1"
	}))

	second := c.send(t.Context(), id, "二つ目")
	assert.Equal(t, "二つ目の答え", second.latest().Content)
	assert.False(t, second.has(func(d *session.Delegation) bool { return len(d.Steps) > 0 && d.Steps[0].ID == claude.StartStepID }), "使い回すときは、起動中と見せないこと")
	assert.EqualValues(t, 1, c.launches.Load(), "続きの発言では起動し直さないこと")
	assert.Equal(t, "claude-1", c.delegate.tasks[1].Resume)
	log, err := c.client.Log.List()
	require.NoError(t, err)
	require.Len(t, log, 2)
	assert.Equal(t, session.DelegationDone, log[0].Status)
}

func TestJob_ContinuesAfterLeaving(t *testing.T) {
	c := newCloud(t)
	proceed := make(chan struct{})
	c.delegate.run = func(_ context.Context, _ claude.Task, emit func(claude.Event)) (claude.Result, error) {
		emit(step("t1"))
		<-proceed
		return claude.Result{Reply: "できました"}, nil
	}
	id := c.session()
	ctx, leave := context.WithCancel(t.Context())
	left := make(chan struct{})
	go func() {
		defer close(left)
		c.send(ctx, id, "やって")
	}()
	require.Eventually(t, func() bool {
		s, err := c.service.Get(t.Context(), id)
		return err == nil && len(s.Messages) == 2 && hasStep("t1")(s.Messages[1])
	}, 10*time.Second, 10*time.Millisecond)
	leave()
	<-left

	// サービスが止まって、起動し直しても、続きが見える。
	c.service.Close()
	c.service = c.newService()
	working := c.last(id)
	assert.Equal(t, session.DelegationRunning, working.Delegation.Status)
	assert.True(t, hasStep("t1")(working))
	out := &output{}
	close(proceed)
	require.NoError(t, c.service.Follow(t.Context(), id, working.ID, out))
	assert.Equal(t, "できました", out.latest().Content)
}

func TestJob_AsksForAccess(t *testing.T) {
	c := newCloud(t)
	c.delegate.run = func(ctx context.Context, task claude.Task, _ func(claude.Event)) (claude.Result, error) {
		if task.Ask(ctx, claude.GroupOf("pypi.org")) && !task.Ask(ctx, claude.GroupOf("example.com")) {
			return claude.Result{Reply: "片方だけ"}, nil
		}
		return claude.Result{}, errors.New("unexpected answers")
	}
	id := c.session()
	asking := func(host string) func(session.Message) bool {
		return func(m session.Message) bool {
			return m.Delegation != nil && m.Delegation.Access != nil && m.Delegation.Access.Hosts[0] == host
		}
	}
	out, closed := c.open(id, "やって", asking("pypi.org"))
	first := out.latest().Delegation.Access.ID
	require.ErrorIs(t, c.service.AnswerAccess(t.Context(), id, "other", true, false), chat.ErrNoRequest)
	require.NoError(t, c.service.AnswerAccess(t.Context(), id, first, true, true))
	require.ErrorIs(t, c.service.AnswerAccess(t.Context(), id, first, false, false), chat.ErrNoRequest, "返事は一度だけ受け付けること")
	require.Eventually(t, func() bool { return asking("example.com")(out.latest()) }, 10*time.Second, 5*time.Millisecond)
	require.NoError(t, c.service.AnswerAccess(t.Context(), id, out.latest().Delegation.Access.ID, false, true))
	<-closed

	assert.Equal(t, "片方だけ", out.latest().Content)
	settings, err := c.client.Settings.Get()
	require.NoError(t, err)
	assert.Equal(t, []string{"pypi"}, settings.AllowedHosts, "許可した相手だけを覚えること")
}

func TestJob_Stop(t *testing.T) {
	t.Run("正常系: 作業の途中で止め、続きから再開できる", func(t *testing.T) {
		c := newCloud(t)
		c.delegate.run = untilStopped
		id := c.session()
		out, closed := c.open(id, "やって", hasStep("t1"))
		require.NoError(t, c.service.Stop(t.Context(), id))
		<-closed
		stopped := out.latest()
		assert.Equal(t, session.DelegationStopped, stopped.Delegation.Status)
		assert.Equal(t, session.StepFailed, stopped.Delegation.Steps[0].Status)
		require.ErrorIs(t, c.service.Stop(t.Context(), id), chat.ErrNotRunning)

		c.delegate.run = nil
		reply, err := c.service.Answer(t.Context(), id, stopped.ID, chat.Answer{Action: chat.ActionResume})
		require.NoError(t, err)
		require.NoError(t, reply(t.Context(), out))
		assert.Equal(t, "できました", out.latest().Content)
		assert.Contains(t, c.delegate.prompts()[1], "続き")
		assert.EqualValues(t, 1, c.launches.Load())
	})

	t.Run("正常系: ジョブが動き出す前に止めると、作業を始めない", func(t *testing.T) {
		c := newCloud(t)
		c.stuck.Store(true)
		id := c.session()
		out, closed := c.open(id, "やって", hasStep(claude.StartStepID))
		require.NoError(t, c.service.Stop(t.Context(), id))
		<-closed
		assert.Equal(t, session.DelegationStopped, out.latest().Delegation.Status)

		c.startJob()
		time.Sleep(10 * timing.Poll)
		assert.Empty(t, c.delegate.prompts())
	})
}

func TestJob_Dies(t *testing.T) {
	t.Run("異常系: 知らせが途絶えたら止まったと見せ、続きから再開できる", func(t *testing.T) {
		c := newCloud(t)
		c.delegate.run = untilStopped
		id := c.session()
		out, closed := c.open(id, "やって", hasStep("t1"))
		// 突然いなくなったジョブを、知らせが古いままになっていることで再現する。
		require.NoError(t, c.bucket.Update(t.Context(), ".go-llama-chat/job-progress.json", func(old []byte) ([]byte, error) {
			return replaceJSON(t, old, map[string]any{"aliveAt": time.Now().Add(-time.Hour)}), nil
		}))
		<-closed
		failed := out.latest()
		assert.Equal(t, session.DelegationFailed, failed.Delegation.Status)
		assert.Contains(t, failed.Delegation.Error, "止まりました")
		assert.Equal(t, session.StepFailed, failed.Delegation.Steps[0].Status, "途中の経過を残すこと")
		c.jobs.Wait() // 代わられたことに気付いて、自分から終わる
		assert.Equal(t, session.DelegationFailed, c.last(id).Delegation.Status, "代わられたジョブが、結果を上書きしないこと")

		c.delegate.run = nil
		reply, err := c.service.Answer(t.Context(), id, failed.ID, chat.Answer{Action: chat.ActionResume})
		require.NoError(t, err)
		require.NoError(t, reply(t.Context(), out))
		assert.Equal(t, "できました", out.latest().Content)
		assert.Empty(t, out.latest().Delegation.Error)
		assert.EqualValues(t, 2, c.launches.Load())
	})

	t.Run("正常系: 外から終わらせられるときは、そこまでを保存する", func(t *testing.T) {
		c := newCloud(t)
		c.delegate.run = untilStopped
		id := c.session()
		out, closed := c.open(id, "やって", hasStep("t1"))
		c.terminate()
		<-closed
		assert.Equal(t, session.DelegationStopped, out.latest().Delegation.Status)
	})

	t.Run("異常系: 起動できない", func(t *testing.T) {
		c := newCloud(t)
		c.broken.Store(true)
		id := c.session()
		assert.Equal(t, session.DelegationFailed, c.send(t.Context(), id, "やって").latest().Delegation.Status)
		c.broken.Store(false)
		assert.Equal(t, session.DelegationDone, c.send(t.Context(), id, "もう一度").latest().Delegation.Status)
	})
}

func TestJob_OnlyOneAtATime(t *testing.T) {
	c := newCloud(t)
	c.delegate.run = untilStopped
	first, second := c.session(), c.session()
	_, closed := c.open(first, "やって", hasStep("t1"))

	refused := c.send(t.Context(), second, "こちらも").latest()
	assert.Equal(t, session.DelegationFailed, refused.Delegation.Status)
	assert.Contains(t, refused.Delegation.Error, "別の会話")
	require.NoError(t, c.service.Warm(t.Context(), second, nil, false))
	assert.EqualValues(t, 1, c.launches.Load(), "作業を止めてまで用意しないこと")

	require.NoError(t, c.service.Stop(t.Context(), first))
	<-closed
	c.delegate.run = nil
	assert.Equal(t, "できました", c.send(t.Context(), second, "もう一度").latest().Content)
	assert.EqualValues(t, 2, c.launches.Load(), "作業していないジョブは、別の会話のために終わらせること")
}

func TestJob_Warm(t *testing.T) {
	c := newCloud(t)
	repository := &session.CodeRepository{GitHub: "o/r"}
	require.NoError(t, c.service.Warm(t.Context(), "", repository, false))
	require.NoError(t, c.service.Warm(t.Context(), "", repository, false))
	require.Eventually(t, func() bool {
		c.delegate.mu.Lock()
		defer c.delegate.mu.Unlock()
		return len(c.delegate.warms) == 1 && c.delegate.warms[0] == "||o/r"
	}, 5*time.Second, 5*time.Millisecond, "まだ会話がなくても用意すること")

	reply, err := c.service.Send(t.Context(), chat.Request{SessionID: c.session(), Text: "直して", Repository: repository})
	require.NoError(t, err)
	require.NoError(t, reply(t.Context(), &output{}))
	assert.EqualValues(t, 1, c.launches.Load(), "先に起動したジョブを使うこと")

	c.service.Reset(t.Context())
	c.jobs.Wait()
	require.NoError(t, c.service.Warm(t.Context(), "", nil, false))
	assert.EqualValues(t, 2, c.launches.Load(), "ログインし直したら、起動し直すこと")
}

func TestJob_WarmKeepsCurrent(t *testing.T) {
	c := newCloud(t)
	require.NoError(t, c.service.Warm(t.Context(), "", nil, true))
	assert.EqualValues(t, 1, c.launches.Load(), "動いているジョブがなければ、起動すること")

	id := c.session()
	c.send(t.Context(), id, "一つ目")
	require.NoError(t, c.service.Warm(t.Context(), "", nil, true))
	assert.Equal(t, "できました", c.send(t.Context(), id, "二つ目").latest().Content)
	assert.EqualValues(t, 1, c.launches.Load(), "会話の作業環境を残すこと")

	require.NoError(t, c.service.Warm(t.Context(), "", nil, false))
	assert.EqualValues(t, 2, c.launches.Load(), "新しい会話のために入れ替えること")
}

func TestJob_FinishesWhenIdle(t *testing.T) {
	c := newCloud(t)
	c.idle = 10 * timing.Poll
	id := c.session()
	c.send(t.Context(), id, "一つ目")
	c.jobs.Wait()
	assert.Equal(t, "できました", c.send(t.Context(), id, "二つ目").latest().Content)
	assert.EqualValues(t, 2, c.launches.Load())
}

func TestJob_DuplicateLaunch(t *testing.T) {
	c := newCloud(t)
	require.NoError(t, c.service.Warm(t.Context(), "", nil, false))
	require.Eventually(t, func() bool {
		c.delegate.mu.Lock()
		defer c.delegate.mu.Unlock()
		return len(c.delegate.warms) == 1
	}, 5*time.Second, 5*time.Millisecond)
	extra := chat.Job{Runner: c.runner(c.delegate), Data: c.bucket, Idle: time.Minute, Timing: timing}
	require.NoError(t, extra.Run(t.Context()), "同じ指示で2つ起動しても、片方はすぐに終わること")
}

func TestJob_StoresFiles(t *testing.T) {
	c := newCloud(t)
	c.delegate.run = func(ctx context.Context, task claude.Task, _ func(claude.Event)) (claude.Result, error) {
		// 作業場所を作り、本物と同じ場所にファイルを置く。
		dir := c.delegate.Workspaces.Dir(task.SessionID)
		writeFile(t, dir, "out/report.md", "# 結果")
		return claude.Result{Files: []session.DelegationFile{{Path: "out/report.md", Size: 8}}}, ctx.Err()
	}
	id := c.session()
	c.send(t.Context(), id, "書いて")

	file := c.last(id).Delegation.Files[0]
	assert.False(t, file.Expired, "サービスに作業場所がなくても、見られること")
	content, err := c.client.Workspaces.OpenFile(t.Context(), id, file)
	require.NoError(t, err)
	defer func() { _ = content.Close() }()
	data, err := io.ReadAll(content)
	require.NoError(t, err)
	assert.Equal(t, "# 結果", string(data))
	saved, err := c.client.Workspaces.Save(t.Context(), id, "題名", file)
	require.NoError(t, err)
	assert.Equal(t, "Claude/題名/out/report.md", saved)

	require.NoError(t, c.bucket.Remove(t.Context(), file.StoredPath))
	assert.True(t, c.last(id).Delegation.Files[0].Expired, "古くなって消したファイルは、消えたと伝えること")
}
