package deploytest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// rolledBack is the outcome of a run that went from the image bad back to one.
func rolledBack() outcome {
	want := running(api("one"), "")
	want.code, want.failed = 1, api("bad")
	return want
}

// v1 is an image with the first migration that answers.
var v1 = behaviour{Healthy: true, Migrations: "v1"}

// newDatabaseHost returns a host on the image one, which knows migration 1,
// with a row in its database.
func newDatabaseHost(t *testing.T) *host {
	t.Helper()
	h := newRunningHost(t, v1)
	h.insert("kept")
	return h
}

// insert writes a row as the image one does while it runs.
func (h *host) insert(name string) {
	h.t.Helper()
	db, err := openStore(h, migrationSets["v1"])
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	err = db.Write(h.t.Context(), func(ctx context.Context) error {
		tx, err := db.WriteTx(ctx)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO a(name) VALUES (?)", name)
		return err
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

// rows opens the database as the image one does and returns the names in it.
func (h *host) rows() []string {
	h.t.Helper()
	db, err := openStore(h, migrationSets["v1"])
	if err != nil {
		h.t.Fatalf("the previous image cannot open the database: %v", err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Reader().QueryContext(h.t.Context(), "SELECT name FROM a ORDER BY id")
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			h.t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	return names
}

// checkRows fails unless the database holds exactly the rows names.
func (h *host) checkRows(names ...string) {
	h.t.Helper()
	if got := h.rows(); !slices.Equal(got, names) {
		h.t.Errorf("rows = %q, want %q", got, names)
	}
}

// updateSnapshots returns the snapshots of updates from version 1 or later.
func (h *host) updateSnapshots() []string {
	h.t.Helper()
	paths, err := filepath.Glob(filepath.Join(snapshotDir(h), "pre-migration-v[1-9]*"))
	if err != nil {
		h.t.Fatal(err)
	}
	for i, path := range paths {
		paths[i] = filepath.Base(path)
	}
	return paths
}

// checkNoSnapshots fails when a snapshot of a failed update is left.
func (h *host) checkNoSnapshots() {
	h.t.Helper()
	if left := h.updateSnapshots(); len(left) != 0 {
		h.t.Errorf("snapshots left: %q", left)
	}
}

func TestRollbackWithoutMigration(t *testing.T) {
	t.Parallel()
	for name, bad := range map[string]behaviour{
		"no answer":        {},
		"one request late": {Healthy: true, AnswersAfter: 30},
		"503":              {Answer: "ok\n503"},
		"a redirect":       {Answer: "\n302"},
		"ok and a newline": {Answer: "ok\n\n200"},
		"ok and more":      {Answer: "okay\n200"},
		"a long body":      {Answer: strings.Repeat("ok", 100_000) + "\n200"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newDatabaseHost(t)
			h.publish(apiTag, "bad", bad)
			h.record("mv", "rm")

			got := h.update(rolledBack())

			h.checkRows("kept")
			calls := h.state().Calls
			checkOrder(t, calls,
				"/state/update", "/.env", "docker compose up -d",
				"docker logs --tail 50 "+namedID, "/state/failed", "/state/update",
				"docker stop "+namedID, "/snapshots.sh restore ", "/state/update",
				"/.env", "docker compose up -d", "/healthz", "/snapshots.sh clear ", "rm -f -- "+h.dir+"/state/update")
			// 30 for the image that fails, one for the previous one.
			if requests := h.calls("/healthz"); len(requests) != 31 {
				t.Errorf("%d requests, want 31", len(requests))
			}
			for _, want := range []string{
				"container: log on stdout of " + api("bad"), "container: log on stderr of " + api("bad"), h.dir + "/state/failed",
			} {
				if !strings.Contains(got.stderr, want) {
					t.Errorf("stderr lacks %q:\n%s", want, got.stderr)
				}
			}
		})
	}
}

func TestRollbackRestoresTheDatabase(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, bad, corrected string }{
		{"the second of two migrations fails", "v1, v2, bad v3", "v1, v2, good v3"},
		{"the first migration fails", "v1, bad v2", "v1, v2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newDatabaseHost(t)
			before := h.updateSnapshots()
			h.publish(apiTag, "bad", behaviour{Healthy: true, Migrations: tt.bad, Restarts: 6})

			got := h.update(rolledBack())

			h.checkRows("kept")
			h.checkNoSnapshots()
			if !strings.Contains(got.stderr, "restored pre-migration-v1-to-v") {
				t.Errorf("stderr = %q, want the snapshot restored", got.stderr)
			}
			if older := h.updateSnapshots(); !slices.Equal(older, before) {
				t.Errorf("snapshots = %q, want %q", older, before)
			}
			h.publish(apiTag, "corrected", behaviour{Healthy: true, Migrations: tt.corrected})
			h.update(running(api("corrected"), api("one")))
		})
	}
	// What the second case above would meet without the clear.
	t.Run("the bound refuses a corrected image", func(t *testing.T) {
		t.Parallel()
		h := newDatabaseHost(t)
		for range 3 {
			h.advance(time.Second)
			if db, err := openStore(h, migrationSets["v1, bad v2"]); err == nil {
				_ = db.Close()
				t.Fatal("the bad migration was applied")
			}
		}
		h.advance(time.Second)
		if n := len(h.updateSnapshots()); n != 3 {
			t.Fatalf("%d snapshots, want 3", n)
		}
		if db, err := openStore(h, migrationSets["v1, v2"]); err == nil {
			_ = db.Close()
			t.Error("the corrected image starts, so the clear proves nothing")
		}
	})
}

func TestUpFailureRollsBack(t *testing.T) {
	t.Parallel()
	h := newDatabaseHost(t)
	h.publish(apiTag, "bad", behaviour{UpFails: true})
	got := h.update(rolledBack())
	h.checkRows("kept")
	if !strings.Contains(got.stderr, "port is already allocated") {
		t.Errorf("stderr = %q, want what docker compose up said", got.stderr)
	}
	checkOrder(t, h.state().Calls, "docker compose up -d", "docker logs", "docker stop", "docker compose up -d", "/healthz")
	if requests := h.calls("/healthz"); len(requests) != 1 {
		t.Errorf("%d requests, want only the one to the previous image", len(requests))
	}
}

func TestPreviousUnhealthyKeepsSnapshots(t *testing.T) {
	t.Parallel()
	for name, previous := range map[string]behaviour{
		"no answer": {Migrations: "v1"},
		"no start":  {UpFails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newDatabaseHost(t)
			h.publish(apiTag, "one", previous)
			h.publish(apiTag, "bad", behaviour{Migrations: "v1, v2, bad v3", Restarts: 1})
			want := rolledBack()
			if previous.UpFails {
				want.container = "created " + api("one")
			}
			h.update(want)
			if n := len(h.updateSnapshots()); n != 2 {
				t.Errorf("%d snapshots, want both", n)
			}
			h.checkRows("kept")
		})
	}
}

func TestFailedImageIsSkipped(t *testing.T) {
	t.Parallel()
	h := newDatabaseHost(t)
	h.publish(apiTag, "bad", behaviour{})
	h.update(rolledBack())
	for range 2 {
		h.advance(5 * time.Minute)
		if got := h.unchanged(1); strings.Count(got.stderr, "\n") != 1 || !strings.Contains(got.stderr, api("bad")) {
			t.Errorf("stderr = %q, want one line that names the image", got.stderr)
		}
	}
	h.publish(apiTag, "three", v1)
	h.update(running(api("three"), api("one")))
}

func TestStopFailureTouchesNothing(t *testing.T) {
	t.Parallel()
	h := newDatabaseHost(t)
	since := h.Now().Format(startedLayout)
	h.publish(apiTag, "bad", behaviour{Migrations: "v1, v2, bad v3", Restarts: 1})
	h.setState(func(s *fakeState) { s.StopFails = true })
	pending := outcome{
		code: 1, container: "restarting " + api("bad"), image: api("bad"), failed: api("bad"),
		update: updateFile("rollback", api("bad"), api("one"), since),
	}
	h.update(pending)
	data := tree(t, h.data())
	h.advance(5 * time.Minute)
	h.update(pending)
	if now := tree(t, h.data()); now != data {
		t.Errorf("data/ changed from\n%s\nto\n%s", data, now)
	}
	if calls := h.calls("setpriv"); len(calls) != 0 {
		t.Errorf("called %q", calls)
	}

	h.setState(func(s *fakeState) { s.StopFails = false })
	h.update(rolledBack())
	h.checkRows("kept")
}

// TestRollbackStopsAContainerWithoutItsName: a docker compose up killed
// halfway left the failed image running under a temporary name. The fake
// setpriv fails the test when a restore meets a container that runs.
func TestRollbackStopsAContainerWithoutItsName(t *testing.T) {
	t.Parallel()
	bad := behaviour{Migrations: "v1, v2, bad v3", Restarts: 1}
	check := func(t *testing.T, h *host) {
		t.Helper()
		h.checkRows("kept")
		h.checkNoSnapshots()
		if left := h.state().Unnamed; left != nil {
			t.Errorf("%v is left", left)
		}
	}
	t.Run("killed in the start", func(t *testing.T) {
		t.Parallel()
		h := newDatabaseHost(t)
		h.publish(apiTag, "bad", bad)
		h.setState(func(s *fakeState) { s.KillInUp = true })
		if got := h.run("update.sh"); got.code != -1 {
			t.Fatalf("update.sh = %+v, want it killed", got)
		}
		h.advance(5 * time.Minute)
		mentions(t, h.update(rolledBack()), "log on stdout of "+api("bad"))
		check(t, h)
	})
	for name, old := range map[string]*container{
		"in the phase rollback":                       nil,
		"in the phase rollback, beside the old image": {Image: api("one"), Status: "running"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newDatabaseHost(t)
			since := h.Now().Format(startedLayout)
			h.publish(apiTag, "bad", bad)
			if db, err := openStore(h, migrationSets[bad.Migrations]); err == nil {
				_ = db.Close()
				t.Fatal("the bad migration was applied")
			}
			h.stateFile("failed", "image="+api("bad")+"\nat="+since+"\n")
			h.pending("rollback", api("bad"), api("one"), since)
			h.setState(func(s *fakeState) {
				s.Container, s.Unnamed = old, &container{Image: api("bad"), Status: "restarting"}
			})
			h.update(rolledBack())
			check(t, h)
		})
	}
	t.Run("killed in the start of the previous image", func(t *testing.T) {
		t.Parallel()
		h := newDatabaseHost(t)
		h.publish(apiTag, "bad", bad)
		since := h.Now().Format(startedLayout)
		h.stateFile("failed", "image="+api("bad")+"\nat="+since+"\n")
		h.pending("restored", api("bad"), api("one"), since)
		h.setState(func(s *fakeState) {
			s.Container, s.Unnamed = nil, &container{Image: api("one"), Status: "running"}
		})
		h.update(rolledBack())
		check(t, h)
	})
	t.Run("not stopped", func(t *testing.T) {
		t.Parallel()
		h := newDatabaseHost(t)
		h.publish(apiTag, "bad", bad)
		h.pending("rollback", api("bad"), api("one"), started)
		h.setState(func(s *fakeState) {
			s.Container, s.Unnamed, s.StopFails = nil, &container{Image: api("bad"), Status: "restarting"}, true
		})
		mentions(t, h.run("update.sh"), "docker stop "+unnamedID)
		if calls := h.calls("setpriv"); len(calls) != 0 {
			t.Errorf("called %q", calls)
		}
	})
}

// TestRefusedFilesAreNamed: an update cut off, and files Compose refuses since
// then. The images are not to blame, and none runs.
func TestRefusedFilesAreNamed(t *testing.T) {
	t.Parallel()
	refuse := func(h *host) { h.setState(func(s *fakeState) { s.ConfigFails = true }) }
	check := func(t *testing.T, h *host, got result, wants, bad []string) {
		t.Helper()
		last := got.stderr[strings.LastIndex(strings.TrimSuffix(got.stderr, "\n"), "\n")+1:]
		for _, want := range append(wants, h.dir+"/ops-copilot.env", h.dir+"/compose.yaml", "docker compose up -d") {
			if !strings.Contains(last, want) {
				t.Errorf("no %q in the last message:\n%s", want, last)
			}
		}
		for _, bad := range append(bad, "stays in place", "docker logs") {
			if strings.Contains(last, bad) {
				t.Errorf("%q in the last message:\n%s", bad, last)
			}
		}
	}

	t.Run("start", func(t *testing.T) {
		t.Parallel()
		h := newDatabaseHost(t)
		h.publish(apiTag, "two", v1)
		h.pending("start", api("two"), api("one"), h.Now().Format(startedLayout))
		refuse(h)
		// The table of ADR 0028 decision 6 is kept: it is a rollback.
		want := outcome{code: 1, container: "exited " + api("one"), image: api("one"), failed: api("two")}
		check(t, h, h.update(want),
			[]string{api("two") + " could not be started", api("one") + " was not started", "delete " + h.dir + "/state/failed"},
			[]string{" failed,", " failed;"})
		h.checkRows("kept")
	})
	t.Run("start of the first image", func(t *testing.T) {
		t.Parallel()
		h := newUpdateHost(t)
		h.publish(apiTag, "one", good)
		h.pending("start", api("one"), "", started)
		refuse(h)
		check(t, h, h.update(outcome{code: 1, container: "none", image: api("one")}),
			[]string{api("one") + " could not be started"}, []string{"failed"})
	})
	t.Run("restored", func(t *testing.T) {
		t.Parallel()
		h := newDatabaseHost(t)
		h.publish(apiTag, "bad", behaviour{})
		h.stateFile("failed", "image="+api("bad")+"\nat="+started+"\n")
		h.pending("restored", api("bad"), api("one"), h.Now().Format(startedLayout))
		h.setState(func(s *fakeState) { s.Container.Status = "exited" })
		refuse(h)
		want := rolledBack()
		want.container = "exited " + api("one")
		check(t, h, h.update(want),
			[]string{api("bad") + " failed", api("one") + " was not started"}, []string{api("bad") + " could not be started"})
	})
}

func TestRollbackWithNoContainer(t *testing.T) {
	t.Parallel()
	h := newDatabaseHost(t)
	h.publish(apiTag, "bad", behaviour{NoContainer: true})
	h.update(rolledBack())
	h.checkRows("kept")
	if calls := h.calls("docker stop"); len(calls) != 0 {
		t.Errorf("called %q", calls)
	}
}

func TestRestoreFailureIsRetried(t *testing.T) {
	t.Parallel()
	h := newDatabaseHost(t)
	since := h.Now().Format(startedLayout)
	h.publish(apiTag, "bad", behaviour{Migrations: "v1, v2, bad v3", Restarts: 1})
	h.setState(func(s *fakeState) { s.DiskFree = 0 })
	for range 2 {
		h.update(outcome{
			code: 1, container: "exited " + api("bad"), image: api("bad"), failed: api("bad"),
			update: updateFile("rollback", api("bad"), api("one"), since),
		})
		if n := len(h.updateSnapshots()); n != 2 {
			t.Errorf("%d snapshots, want both", n)
		}
		h.advance(5 * time.Minute)
	}
	h.setState(func(s *fakeState) { s.DiskFree = 1 << 30 })
	h.update(rolledBack())
	h.checkRows("kept")
	h.checkNoSnapshots()
}

// TestMissingDirectoryWithPendingUpdate: a pending update is finished without
// the check, and ends as ADR 0035 says in its Consequences.
func TestMissingDirectoryWithPendingUpdate(t *testing.T) {
	t.Parallel()
	// newPendingHost returns a host in a phase of the update from one to two.
	newPendingHost := func(t *testing.T, phase string) *host {
		t.Helper()
		h := newRunningHost(t, good)
		h.publish(apiTag, "two", good)
		h.pending(phase, api("two"), api("one"), started)
		if phase != "start" {
			h.stateFile("failed", "image="+api("two")+"\nat="+started+"\n")
		}
		if phase == "restored" {
			h.setState(func(s *fakeState) { s.Container.Status = "exited" })
		}
		return h
	}
	stopped := outcome{code: 1, container: "exited " + api("one"), image: api("one"), failed: api("two")}

	for _, name := range []string{"data", "claude"} {
		t.Run("the new image runs, without "+name, func(t *testing.T) {
			t.Parallel()
			h := newPendingHost(t, "start")
			h.settings("OPS_COPILOT_IMAGE=" + api("two") + "\n")
			h.setState(func(s *fakeState) { s.Container.Image = api("two") })
			h.lose(name)
			want := running(api("two"), api("one"))
			want.code = 1
			got := h.update(want)
			_, rest, finished := strings.Cut(got.stderr, "now on "+api("two"))
			if !finished || !strings.Contains(rest, filepath.Join(h.dir, name)+" is missing") {
				t.Errorf("stderr = %q, want the update finished, then the refusal", got.stderr)
			}
		})
	}
	for _, tt := range []struct{ phase, name string }{
		{"start", "claude"}, {"rollback", "claude"}, {"restored", "claude"}, {"restored", "data"},
	} {
		t.Run(tt.phase+" without "+tt.name, func(t *testing.T) {
			t.Parallel()
			h := newPendingHost(t, tt.phase)
			h.lose(tt.name)
			mentions(t, h.update(stopped), "bind source path does not exist", "failed too; it stays in place")
		})
	}
	for _, phase := range []string{"start", "rollback"} {
		t.Run(phase+" without data", func(t *testing.T) {
			t.Parallel()
			h := newPendingHost(t, phase)
			h.lose("data")
			want := stopped
			want.update = updateFile("rollback", api("two"), api("one"), started)
			if phase == "start" {
				want.image = api("two")
			}
			for range 2 {
				mentions(t, h.update(want), "is not a directory", "the database was not restored")
			}
			mkdir(t, h.data(), 0o700)
			want = running(api("one"), "")
			want.code, want.failed = 1, api("two")
			h.update(want)
		})
	}
}

func TestFirstImageFailureStays(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		first  behaviour
		status string
	}{
		"no answer": {behaviour{}, "running"},
		"no start":  {behaviour{UpFails: true}, "created"},
		"migration": {behaviour{Migrations: "v1, bad v2"}, "restarting"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newUpdateHost(t)
			h.publish(apiTag, "one", tt.first)
			got := h.update(outcome{code: 1, container: tt.status + " " + api("one"), image: api("one")})
			if !strings.Contains(got.stderr, "docker compose up -d") {
				t.Errorf("stderr = %q, want what to do next", got.stderr)
			}
			if calls := append(h.calls("docker stop"), h.calls("setpriv")...); len(calls) != 0 {
				t.Errorf("called %q", calls)
			}
		})
	}
}

// killPoints returns the numbers of the calls to kill a script at: every one,
// but only the first and the last of the requests in a row, and of the sleeps
// between them.
func killPoints(calls []string) []int {
	command := func(i int) string {
		if i < 0 || i >= len(calls) {
			return ""
		}
		name, _, _ := strings.Cut(calls[i], " ")
		return name
	}
	var points []int
	for i := range calls {
		if name := command(i); (name == "curl" || name == "sleep") && command(i-2) == name && command(i+2) == name {
			continue
		}
		points = append(points, i+1)
	}
	return points
}

func TestResume(t *testing.T) {
	t.Parallel()
	restores := func(h *host) int { return len(h.calls("/snapshots.sh restore ")) }

	t.Run("start, the new image answers", func(t *testing.T) {
		t.Parallel()
		h := newDatabaseHost(t)
		h.publish(apiTag, "two", v1)
		h.pending("start", api("two"), api("one"), h.Now().Format(startedLayout))
		h.update(running(api("two"), api("one")))
		checkOrder(t, h.state().Calls, "docker compose up -d", "/healthz", "docker pull "+apiTag)
	})
	t.Run("start, the new image fails", func(t *testing.T) {
		t.Parallel()
		h := newDatabaseHost(t)
		h.publish(apiTag, "bad", behaviour{Migrations: "v1, v2, bad v3", Restarts: 1})
		// The run that was killed got as far as applying migration 2.
		since := h.Now().Format(startedLayout)
		if db, err := openStore(h, migrationSets["v1, v2, bad v3"]); err == nil {
			_ = db.Close()
			t.Fatal("the bad migration was applied")
		}
		h.pending("start", api("bad"), api("one"), since)
		h.advance(5 * time.Minute)
		h.update(rolledBack())
		h.checkRows("kept")
		h.checkNoSnapshots()
		if calls := h.calls(" " + since); len(calls) != 2 {
			t.Errorf("snapshots.sh got the start of the killed run in %q, want both calls", calls)
		}
	})
	t.Run("restored", func(t *testing.T) {
		t.Parallel()
		h := newDatabaseHost(t)
		since := h.Now().Format(startedLayout)
		h.publish(apiTag, "bad", behaviour{})
		h.stateFile("failed", "image="+api("bad")+"\nat="+since+"\n")
		h.pending("restored", api("bad"), api("one"), since)
		if db, err := openStore(h, migrationSets["v1, bad v2"]); err == nil {
			_ = db.Close()
			t.Fatal("the bad migration was applied")
		}
		// The previous image was started and wrote before the kill.
		h.insert("written since")
		h.update(rolledBack())
		if n := restores(h); n != 0 {
			t.Errorf("%d restores, want none", n)
		}
		h.checkRows("kept", "written since")
		h.checkNoSnapshots()
	})

	scenarios := []struct {
		name    string
		arrange func(t *testing.T) *host
		want    outcome
	}{
		{"an update", func(t *testing.T) *host {
			h := newDatabaseHost(t)
			h.publish(apiTag, "two", v1)
			if got := h.run("update.sh"); got.code != 0 {
				t.Fatalf("the second image: %+v", got)
			}
			h.publish(apiTag, "three", behaviour{Healthy: true, Migrations: "v1", AnswersAfter: 3})
			return h
		}, running(api("three"), api("two"))},
		{"a rollback", func(t *testing.T) *host {
			h := newDatabaseHost(t)
			h.publish(apiTag, "bad", behaviour{Migrations: "v1, v2, bad v3", Restarts: 2})
			return h
		}, rolledBack()},
	}
	for _, sc := range scenarios {
		// prepare returns the host just before the run to kill.
		prepare := func(t *testing.T) *host {
			t.Helper()
			h := sc.arrange(t)
			h.record(recordable...)
			h.setState(func(s *fakeState) { s.Calls = nil })
			return h
		}
		check := func(t *testing.T, h *host) {
			t.Helper()
			h.checkRows("kept")
			h.checkNoSnapshots()
			var pinned []string
			for _, image := range h.state().Images {
				if strings.Contains(image, "@") {
					pinned = append(pinned, image)
				}
			}
			if len(pinned) != 2 {
				t.Errorf("images = %q, want two", pinned)
			}
		}
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			whole := prepare(t)
			whole.update(sc.want)
			check(t, whole)
			for _, at := range killPoints(whole.state().Calls) {
				call := strings.ReplaceAll(whole.state().Calls[at-1], whole.dir, "")
				t.Run(fmt.Sprintf("killed at %d %.60s", at, call), func(t *testing.T) {
					t.Parallel()
					h := prepare(t)
					h.setState(func(s *fakeState) { s.KillAt = at })
					if got := h.run("update.sh"); got.code != -1 {
						t.Fatalf("update.sh = %+v, want it killed", got)
					}
					h.advance(5 * time.Minute)
					startedPrevious := strings.HasPrefix(h.content("state/update"), "phase=restored\n")
					before := restores(h)
					h.setState(func(s *fakeState) { s.KillAt = 0 })
					h.update(sc.want)
					check(t, h)
					if again := restores(h) - before; startedPrevious && again != 0 {
						t.Error("restored again after the previous image could start")
					}
				})
			}
		})
	}
}

func TestBadStateFileStops(t *testing.T) {
	t.Parallel()
	whole := updateFile("start", api("two"), api("one"), started)
	tests := []struct{ name, file, content string }{
		{"empty", "update", ""},
		{"cut off", "update", whole[:len(whole)/2]},
		{"another phase", "update", updateFile("begin", api("two"), api("one"), started)},
		{"a line twice", "update", "phase=start\n" + whole},
		{"another line", "update", whole + "more=x\n"},
		{"a blank line", "update", whole + "\nx"},
		{"no new image", "update", updateFile("start", "", api("one"), started)},
		{"an image without a digest", "update", updateFile("start", apiTag, api("one"), started)},
		{"an image that is an option", "update", updateFile("start", "--all@"+digest("two"), api("one"), started)},
		{"a previous image with a blank", "update", updateFile("start", api("two"), "a b", started)},
		{"a rollback to no image", "update", updateFile("rollback", api("two"), "", started)},
		{"a restored one with no image", "update", updateFile("restored", api("two"), "", started)},
		{"no time", "update", updateFile("start", api("two"), api("one"), "yesterday")},
		{"failed without an image", "failed", "at=" + started + "\n"},
		{"failed without a time", "failed", "image=" + api("bad") + "\n"},
		{"failed is empty", "failed", ""},
		{"previous is empty", "previous", ""},
		{"previous is an option", "previous", "--force\n"},
		{"previous holds two images", "previous", api("two") + "\n" + api("three") + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.file+": "+tt.name, func(t *testing.T) {
			t.Parallel()
			h := newRunningHost(t, good)
			h.publish(apiTag, "two", good)
			h.stateFile(tt.file, tt.content)
			got := h.unchanged(1)
			if !strings.Contains(got.stderr, h.dir+"/state/"+tt.file) {
				t.Errorf("stderr = %q, want the file named", got.stderr)
			}
			// A damaged state/update may stand for a restore cut off.
			if warned := strings.Contains(got.stderr, "half restored"); warned != (tt.file == "update") {
				t.Errorf("the message warns about the database: %v\n%s", warned, got.stderr)
			}
			if calls := h.state().Calls; len(calls) != 0 {
				t.Errorf("called %q", calls)
			}
		})
	}
	t.Run("update: a directory", func(t *testing.T) {
		t.Parallel()
		h := newRunningHost(t, good)
		if err := os.Mkdir(filepath.Join(h.dir, "state", "update"), 0o700); err != nil {
			t.Fatal(err)
		}
		h.unchanged(1)
	})
}
