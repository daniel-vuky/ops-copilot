package investigations_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/investigations"
)

// The calls of fakeRetention, in the order Delete makes them.
const (
	callOld           = "old investigations"
	callNotifications = "report notifications"
	callDelete        = "delete investigations"
	callReports       = "delete reports"
)

// retentionKey marks the context a test gives to Delete.
type retentionKey struct{}

// fakeRetention is both ports of a Retention. It records each call with
// what it was given, and fails the one named failAt with err.
type fakeRetention struct {
	t             *testing.T
	old           []int64
	notifications []int64
	deleted       int
	failAt        string
	err           error
	calls         []string
}

// call records one call and returns the error it is to fail with.
func (f *fakeRetention) call(ctx context.Context, name string, args ...any) error {
	f.t.Helper()
	if ctx.Value(retentionKey{}) == nil {
		f.t.Errorf("%s: called without the caller's context", name)
	}
	f.calls = append(f.calls, fmt.Sprintf("%s%v", name, args))
	if f.failAt == name {
		return f.err
	}
	return nil
}

func (f *fakeRetention) OldInvestigations(ctx context.Context, before time.Time, limit int) ([]int64, error) {
	if err := f.call(ctx, callOld, before.UnixMilli(), limit); err != nil {
		return nil, err
	}
	return slices.Clone(f.old), nil
}

func (f *fakeRetention) ReportNotifications(ctx context.Context, investigationIDs []int64) ([]int64, error) {
	if err := f.call(ctx, callNotifications, investigationIDs); err != nil {
		return nil, err
	}
	return slices.Clone(f.notifications), nil
}

func (f *fakeRetention) DeleteInvestigations(ctx context.Context, ids []int64) (int, error) {
	if err := f.call(ctx, callDelete, ids); err != nil {
		return 0, err
	}
	return f.deleted, nil
}

func (f *fakeRetention) DeleteReports(ctx context.Context, ids []int64) error {
	return f.call(ctx, callReports, ids)
}

func TestNewRetention(t *testing.T) {
	t.Parallel()
	f := &fakeRetention{t: t}
	for _, tc := range []struct {
		name    string
		repo    investigations.RetentionRepository
		reports investigations.ReportNotifications
		want    string
	}{
		{"no repository", nil, f, "investigations: retention: nil repository"},
		{"no report notifications", f, nil, "investigations: retention: nil report notifications"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, err := investigations.NewRetention(tc.repo, tc.reports)
			if r != nil || err == nil || err.Error() != tc.want {
				t.Errorf("NewRetention = %v, %v, want nil and %q", r, err, tc.want)
			}
		})
	}
}

func TestRetentionDelete(t *testing.T) {
	t.Parallel()
	before := time.UnixMilli(1_790_000_000_123)
	errStep := errors.New("the step failed")
	oldCall := callOld + "[1790000000123 10]"
	notificationsCall := callNotifications + "[[3 5]]"
	deleteCall := callDelete + "[[3 5]]"
	reportsCall := callReports + "[[71 72 73]]"

	for _, tc := range []struct {
		name   string
		old    []int64
		failAt string
		want   int
		calls  []string
		// step is what the error says before the cause; "" is no error.
		step string
	}{
		{
			name:  "deletes in order",
			old:   []int64{3, 5},
			want:  2,
			calls: []string{oldCall, notificationsCall, deleteCall, reportsCall},
		},
		{name: "nothing old", calls: []string{oldCall}},
		{
			name:   "finding the old ones fails",
			old:    []int64{3, 5},
			failAt: callOld,
			calls:  []string{oldCall},
			step:   "find the old ones",
		},
		{
			name:   "finding the notifications fails",
			old:    []int64{3, 5},
			failAt: callNotifications,
			calls:  []string{oldCall, notificationsCall},
			step:   "find their report notifications",
		},
		{
			name:   "deleting the investigations fails",
			old:    []int64{3, 5},
			failAt: callDelete,
			calls:  []string{oldCall, notificationsCall, deleteCall},
			step:   "delete the investigations",
		},
		{
			name:   "deleting the notifications fails",
			old:    []int64{3, 5},
			failAt: callReports,
			calls:  []string{oldCall, notificationsCall, deleteCall, reportsCall},
			step:   "delete their report notifications",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeRetention{
				t:             t,
				old:           tc.old,
				notifications: []int64{71, 72, 73},
				deleted:       2,
				failAt:        tc.failAt,
				err:           errStep,
			}
			r, err := investigations.NewRetention(f, f)
			if err != nil {
				t.Fatalf("NewRetention: %v", err)
			}

			n, err := r.Delete(context.WithValue(t.Context(), retentionKey{}, true), before, 10)

			if n != tc.want {
				t.Errorf("Delete = %d, want %d", n, tc.want)
			}
			if !reflect.DeepEqual(f.calls, tc.calls) {
				t.Errorf("calls = %q, want %q", f.calls, tc.calls)
			}
			if tc.step == "" {
				if err != nil {
					t.Errorf("Delete: %v", err)
				}
				return
			}
			// The whole text, so no id and no count gets into it.
			want := "investigations: retention: " + tc.step + ": " + errStep.Error()
			if !errors.Is(err, errStep) || err.Error() != want {
				t.Errorf("error = %v, want %q wrapping the cause", err, want)
			}
		})
	}
}
