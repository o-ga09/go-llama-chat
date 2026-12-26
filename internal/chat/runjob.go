package chat

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// Job は、クラウドのジョブとして、JobWorker から頼まれた作業を進める。
type Job struct {
	Runner Runner
	Data   storage.Store
	// Idle は、最後の作業から終わるまでの時間。待っている間も料金がかかる。
	Idle   time.Duration
	Timing Timing
}

// currentTurn は、ジョブが進めている作業。
type currentTurn struct {
	*turnState
	cancel context.CancelCauseFunc
}

// Run は、しばらく頼まれなくなるか、要らなくなるまで、作業を受け続ける。
// ctxが終わったら、作業を止めて結果を保存する。
func (j *Job) Run(ctx context.Context) error {
	box := mailbox{data: j.Data}
	first, _, err := box.order(ctx)
	if ctx.Err() != nil {
		return nil // 何も始めないうちに、終わらせられた
	}
	if err != nil {
		return err
	}
	if first.Job == "" {
		slog.Info("no longer needed")
		return nil
	}
	report := progress{Job: first.Job, AliveAt: time.Now()}
	if err := box.report(ctx, report, true); err != nil {
		if errors.Is(err, errSuperseded) {
			slog.Info("another execution has already started", "job", first.Job)
			return nil
		}
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	slog.Info("job started", "job", first.Job, "session", first.Environment.SessionID)
	if first.Turn == nil {
		env := first.Environment
		if err := j.Runner.Delegate.Warm(ctx, env.SessionID, env.Resume, env.Repository); err != nil {
			slog.Warn("warm up claude", "error", err)
		}
	}

	var turn *currentTurn
	defer func() {
		if turn != nil { // 途中で抜けるときも、作業を残したままにしない
			turn.cancel(errSuperseded)
			turn.wait(context.Background())
		}
	}()
	idleSince, readAt, sent := time.Now(), time.Now(), report
	ticker := time.NewTicker(j.Timing.Poll)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return j.shutdown(box, report, turn)
		}

		now := time.Now()
		o, raw, err := box.order(ctx)
		switch {
		case ctx.Err() != nil:
			continue
		case err != nil:
			// 知らせを届けられないと、サービスは止まったとみなす。別のジョブと重ならないように終わる。
			if now.Sub(readAt) > j.Timing.Lost {
				return fmt.Errorf("lost contact with the service: %w", err)
			}
			slog.Warn("read job order", "error", err)
			continue
		case o.Job != first.Job:
			slog.Info("replaced or dismissed", "job", first.Job)
			return nil
		}
		readAt = now

		if turn != nil {
			turn.obey(o)
			snapshot, done, _ := turn.latest()
			report.Snapshot, report.Done = snapshot, done
			if done {
				turn, idleSince = nil, now
			}
		}
		if turn == nil && o.Turn != nil && o.Turn.ID != report.Turn {
			turn = j.start(*o.Turn)
			report.Turn, report.Done, report.Snapshot = o.Turn.ID, false, nil
		}
		if turn == nil && report.sameAs(sent) && now.Sub(idleSince) >= j.Idle {
			// 間に作業を頼まれていれば、終わらずに続ける。
			if err := box.replace(ctx, raw, order{}); err == nil {
				slog.Info("no more work", "job", first.Job)
				return nil
			} else if !errors.Is(err, errChanged) {
				slog.Warn("finish job", "error", err)
			}
			continue
		}
		if report.sameAs(sent) && now.Sub(sent.AliveAt) < j.Timing.Heartbeat {
			continue
		}
		report.AliveAt = now
		switch err := box.report(ctx, report, false); {
		case errors.Is(err, errSuperseded):
			slog.Info("replaced", "job", first.Job)
			return nil
		case err != nil:
			slog.Warn("report progress", "error", err) // 次の機会にやり直す
		default:
			sent = report
		}
	}
}

// sameAs は、知らせる内容が変わっていないことを返す。
func (p progress) sameAs(sent progress) bool {
	p.AliveAt = sent.AliveAt
	return p == sent
}

// start は作業を始める。ジョブが終わるときも、結果を保存してから終われるように、ctxは引き継がない。
func (j *Job) start(t Turn) *currentTurn {
	ctx, cancel := context.WithCancelCause(context.Background())
	turn := &currentTurn{turnState: newTurnState(t, nil), cancel: cancel}
	go func() {
		defer cancel(nil)
		j.Runner.Run(ctx, t, turn)
		turn.finish()
	}()
	return turn
}

// obey は、停止の指示と、許可の求めへの返事に従う。
func (t *currentTurn) obey(o order) {
	if o.Turn == nil || o.Turn.ID != t.turn.ID || o.Stop == t.turn.ID {
		t.cancel(context.Canceled)
	}
	for id, allow := range o.Answers {
		_, _ = t.answer(id, allow) // 答え終えたものは、もう待っていない
	}
}

// shutdown は、制限時間などで外から終わらせられるときに、作業の結果を残す。
func (j *Job) shutdown(box mailbox, report progress, turn *currentTurn) error {
	ctx := context.Background()
	if turn != nil {
		turn.cancel(context.Canceled)
		turn.wait(context.Background())
		report.Snapshot, _, _ = turn.latest()
		report.Done = true
	}
	report.AliveAt = time.Now()
	if err := box.report(ctx, report, false); err != nil {
		if errors.Is(err, errSuperseded) {
			return nil
		}
		return err
	}
	o, raw, err := box.order(ctx)
	if err != nil || o.Job != report.Job {
		return err
	}
	if o.Turn != nil && o.Turn.ID != report.Turn {
		return nil // 受け取れなかった作業は、サービスが止まったものとして扱う
	}
	if err := box.replace(ctx, raw, order{}); !errors.Is(err, errChanged) {
		return err
	}
	return nil
}
