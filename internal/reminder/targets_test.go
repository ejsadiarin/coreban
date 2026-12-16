package reminder_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ejsadiarin/coreban/internal/reminder"
)

// answer is a target that answers every send with err, counting sends and
// keeping the last.
type answer struct {
	err   error
	sends int
	last  reminder.Notification
}

func (a *answer) Notify(_ context.Context, n reminder.Notification) error {
	a.sends++
	a.last = n
	return a.err
}

var retryLater = fmt.Errorf("unreachable: %w", reminder.ErrRetryLater)

func TestTargetsSendToEveryTargetAndCountAsSentIfAnyTookIt(t *testing.T) {
	cases := map[string]struct {
		ntfy, push error
		want       error // nil: sent
		retry      bool
	}{
		"both take it":                {nil, nil, nil, false},
		"only push has a target":      {reminder.ErrNoTarget, nil, nil, false},
		"ntfy down, push takes it":    {retryLater, nil, nil, false},
		"ntfy refuses, push takes it": {errors.New("ntfy answered 403"), nil, nil, false},
		"neither has a target":        {reminder.ErrNoTarget, reminder.ErrNoTarget, reminder.ErrNoTarget, false},
		"ntfy down, no devices":       {retryLater, reminder.ErrNoTarget, retryLater, true},
		"ntfy down, a device refuses": {retryLater, errors.New("push service answered 400"), retryLater, true},
		"both refuse":                 {errors.New("ntfy answered 403"), errors.New("push service answered 400"), errors.New(""), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ntfy, push := &answer{err: tc.ntfy}, &answer{err: tc.push}
			err := reminder.Targets{{Name: "ntfy", Notifier: ntfy}, {Name: "web push", Notifier: push}}.
				Notify(context.Background(), reminder.Notification{Message: "m"})
			if ntfy.sends != 1 || push.sends != 1 {
				t.Errorf("sends = ntfy %d, push %d; want each target tried once", ntfy.sends, push.sends)
			}
			switch {
			case tc.want == nil && err != nil:
				t.Errorf("err = %v, want sent", err)
			case tc.want != nil && err == nil:
				t.Errorf("sent, want an error")
			case errors.Is(err, reminder.ErrRetryLater) != tc.retry:
				t.Errorf("err = %v, retry later = %v, want %v", err, !tc.retry, tc.retry)
			case errors.Is(tc.want, reminder.ErrNoTarget) && !errors.Is(err, reminder.ErrNoTarget):
				t.Errorf("err = %v, want ErrNoTarget", err)
			}
		})
	}
}

// The browser's copy must not ring over ntfy's on the same phone, where it
// would cut the Emergency vibration short; but it rings if ntfy didn't.
func TestATargetIsToldWhetherAnEarlierOneAlerted(t *testing.T) {
	for name, tc := range map[string]struct {
		ntfy error
		want bool
	}{
		"ntfy took it":      {nil, true},
		"ntfy has no topic": {reminder.ErrNoTarget, false},
		"ntfy is down":      {retryLater, false},
	} {
		t.Run(name, func(t *testing.T) {
			ntfy, push := &answer{err: tc.ntfy}, &answer{}
			err := reminder.Targets{{Name: "ntfy", Notifier: ntfy}, {Name: "web push", Notifier: push}}.
				Notify(context.Background(), reminder.Notification{Message: "m"})
			if err != nil {
				t.Fatal(err)
			}
			if ntfy.last.Alerted || push.last.Alerted != tc.want {
				t.Errorf("alerted = ntfy %v, push %v; want false, %v", ntfy.last.Alerted, push.last.Alerted, tc.want)
			}
		})
	}
}

func TestTargetsNameEachFailedTarget(t *testing.T) {
	err := reminder.Targets{
		{Name: "ntfy", Notifier: &answer{err: errors.New("ntfy answered 403 Forbidden")}},
		{Name: "web push", Notifier: &answer{err: errors.New("push service answered 400 Bad Request")}},
	}.Notify(context.Background(), reminder.Notification{})
	want := "ntfy: ntfy answered 403 Forbidden; web push: push service answered 400 Bad Request"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}
