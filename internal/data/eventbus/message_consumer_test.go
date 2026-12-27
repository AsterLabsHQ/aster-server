package eventbus

import (
	"context"
	"errors"
	"testing"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

type projectionInbox struct {
	eventbusbiz.MessageInbox
	err                error
	failErr            error
	failures, releases int
}

func (i *projectionInbox) Apply(context.Context, eventbusbiz.ReceivedMessage) error { return i.err }
func (i *projectionInbox) Release(context.Context, eventbusbiz.ReceivedMessage) error {
	i.releases++
	return i.err
}
func (i *projectionInbox) Fail(_ context.Context, _ eventbusbiz.ReceivedMessage, err error) (bool, error) {
	i.failures++
	_, definite := eventbusbiz.MessageFailure(err)
	return definite || i.failures >= 5, i.failErr
}

func TestMessageProjection(t *testing.T) {
	inbox := &projectionInbox{}
	projection := MessageProjection{MessageInbox: inbox}
	ctx := t.Context()
	var record eventbusbiz.ReceivedMessage
	for _, err := range []error{nil, errors.New("database offline"), context.DeadlineExceeded, eventbusbiz.ErrMessageOffset} {
		inbox.err = err
		if paused, got := projection.Process(ctx, record, false); paused || !errors.Is(got, err) || inbox.failures != 0 {
			t.Fatalf("infrastructure failure counted: paused %t, err %v, failures %d", paused, got, inbox.failures)
		}
	}
	inbox.err = eventbusbiz.ErrMessageHandler
	for i := 1; i <= 5; i++ {
		if paused, err := projection.Process(ctx, record, false); paused != (i == 5) || !errors.Is(err, inbox.err) || inbox.failures != i {
			t.Fatalf("attempt %d: paused %t, err %v", i, paused, err)
		}
	}
	if paused, err := projection.Process(ctx, record, true); !paused || err == nil || inbox.failures != 5 || inbox.releases != 1 {
		t.Fatal("failed release did not retain the pause")
	}
	inbox.err = nil
	if paused, err := projection.Process(ctx, record, true); paused || err != nil || inbox.releases != 2 {
		t.Fatal("release failed")
	}
	inbox.failures = 0
	inbox.err = eventbusbiz.ErrMessageSequence
	if paused, err := projection.Process(ctx, record, false); !paused || err == nil || inbox.failures != 1 {
		t.Fatal("sequence gap did not pause immediately")
	}
	inbox.failErr = errors.New("database offline")
	if paused, err := projection.Process(ctx, record, false); paused || !errors.Is(err, inbox.failErr) {
		t.Fatal("claimed a pause despite failure to store it")
	}
}
