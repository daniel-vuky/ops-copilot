package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/auth"
	"github.com/daniel-vuky/ops-copilot/internal/knowledge"
	knowsqlite "github.com/daniel-vuky/ops-copilot/internal/knowledge/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/adapters/sqlite"
	"github.com/daniel-vuky/ops-copilot/internal/platform/config"
	"github.com/daniel-vuky/ops-copilot/internal/platform/jobs"
	"github.com/daniel-vuky/ops-copilot/internal/platform/logging"
)

// docsMember is the person of the document end-to-end tests.
const docsMember = "docs@example.test"

// extractWait bounds the wait for an extraction through the real child.
const extractWait = 30 * time.Second

// docBody is the Document JSON of the /api/documents routes.
type docBody struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Type          string `json:"type"`
	SizeBytes     int64  `json:"size_bytes"`
	State         string `json:"state"`
	FailureReason string `json:"failure_reason"`
	UploadedAt    string `json:"uploaded_at"`
	UploadedBy    string `json:"uploaded_by"`
	ChunkCount    int64  `json:"chunk_count"`
}

// docsList is the JSON of GET /api/documents.
type docsList struct {
	Documents []docBody `json:"documents"`
	Usage     struct {
		UsedBytes    int64 `json:"used_bytes"`
		LimitBytes   int64 `json:"limit_bytes"`
		MaxFileBytes int64 `json:"max_file_bytes"`
	} `json:"usage"`
	DisplayTZ string `json:"display_tz"`
}

// knowledgeStarted builds the document library on sched and starts it as
// run does, for a harness without a run service: knowledgeDeps, then the
// scheduler's Recover, then knowledgeStart. The document, MCP and stack
// harnesses use it.
func knowledgeStarted(ctx context.Context, cfg config.Config, db *sqlite.DB, sched *jobs.Scheduler,
	logger *slog.Logger,
) (*knowledge.Service, error) {
	docs, err := knowledgeDeps(cfg, db, sched, logger)
	if err != nil {
		return nil, err
	}
	if err := sched.Recover(ctx); err != nil {
		return nil, err
	}
	if err := knowledgeStart(ctx, docs, logger); err != nil {
		return nil, err
	}
	return docs, nil
}

// docsE2E is a signed-in browser on the whole document library: the
// handler of the binary, knowledgeStarted and the scheduler running, with the
// real extraction child (this test binary, through TestMain).
type docsE2E struct {
	*browser
	csrf string
	// jobLogs holds the scheduler's and the library's log lines.
	jobLogs *lockedBuffer
}

func startDocsE2E(t *testing.T) *docsE2E {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	jobLogs := &lockedBuffer{}
	logger := logging.New(jobLogs, slog.LevelDebug)
	db, err := sqlite.Open(ctx, sqlite.Options{Dir: dir, Logger: logger})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	cfg := e2eConfig(docsMember)
	cfg.DataDir = dir
	cfg.DisplayTZ = "Asia/Ho_Chi_Minh"
	cfg.DocumentMaxFileBytes = 1 << 20
	cfg.DocumentMaxTotalBytes = 10 << 20

	sched := jobs.New(sqlite.NewJobStore(db), db, jobs.Options{Logger: logger})
	svc, err := knowledgeStarted(ctx, cfg, db, sched, logger)
	if err != nil {
		t.Fatalf("knowledgeStarted: %v", err)
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- sched.Run(runCtx) }()
	// Cleanups run last first: the server closes, then the scheduler
	// stops, then the store closes.
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("scheduler: %v", err)
		}
		if t.Failed() {
			t.Logf("job log:\n%s", jobLogs.String())
		}
	})

	idp := newFakeIDP()
	idp.signInAs(auth.Identity{Email: docsMember, EmailVerified: true, Name: "Docs Example"})
	b, _ := startE2EWith(t, httpDeps{Config: cfg, DB: db, Provider: idp, Knowledge: svc})
	b.signIn("/knowledge")
	return &docsE2E{browser: b, csrf: b.me().CSRFToken, jobLogs: jobLogs}
}

// upload sends name and content as POST /api/documents and returns the new
// document, failing unless it answers 201.
func (d *docsE2E) upload(name string, content []byte) docBody {
	d.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	w, err := mw.CreateFormFile("file", name)
	if err != nil {
		d.t.Fatalf("CreateFormFile: %v", err)
	}
	if _, err := w.Write(content); err != nil {
		d.t.Fatalf("write part: %v", err)
	}
	if err := mw.Close(); err != nil {
		d.t.Fatalf("close multipart: %v", err)
	}
	res, resBody := d.doBody(http.MethodPost, "/api/documents", http.Header{
		"Content-Type": {mw.FormDataContentType()},
		"X-Csrf-Token": {d.csrf},
	}, &body)
	if res.StatusCode != http.StatusCreated {
		d.t.Fatalf("POST /api/documents %s: status %d, body %s; want 201", name, res.StatusCode, resBody)
	}
	var doc docBody
	if err := json.Unmarshal(resBody, &doc); err != nil {
		d.t.Fatalf("POST /api/documents: body %s: %v", resBody, err)
	}
	return doc
}

// list fetches GET /api/documents, failing unless it answers 200.
func (d *docsE2E) list() docsList {
	d.t.Helper()
	res, body := d.do(http.MethodGet, "/api/documents", nil)
	if res.StatusCode != http.StatusOK {
		d.t.Fatalf("GET /api/documents: status %d, body %s; want 200", res.StatusCode, body)
	}
	var l docsList
	if err := json.Unmarshal(body, &l); err != nil {
		d.t.Fatalf("GET /api/documents: body %s: %v", body, err)
	}
	return l
}

// settled lists until document id is in a final state (indexed, no_text
// or failed), as the UI's polling does, and returns it. Every list must
// answer 200 meanwhile.
func (d *docsE2E) settled(id int64) docBody {
	d.t.Helper()
	// Allowed poll: the extraction runs on the scheduler, in a child.
	deadline := time.Now().Add(extractWait)
	for {
		var found *docBody
		for _, doc := range d.list().Documents {
			if doc.ID == id {
				found = &doc
			}
		}
		if found == nil {
			d.t.Fatalf("doc %d is not listed", id)
		}
		switch found.State {
		case "indexed", "no_text", "failed":
			return *found
		}
		if time.Now().After(deadline) {
			d.t.Fatalf("doc %d still %s after %s", id, found.State, extractWait)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestDocumentsEndToEnd(t *testing.T) {
	d := startDocsE2E(t)

	empty := d.list()
	if empty.Documents == nil || len(empty.Documents) != 0 || empty.DisplayTZ != "Asia/Ho_Chi_Minh" ||
		empty.Usage.MaxFileBytes != 1<<20 || empty.Usage.LimitBytes != 10<<20 {
		t.Errorf("GET /api/documents on an empty library = %+v", empty)
	}

	md := []byte("# Runbook\n\nRestart the worker, then check the queue.\n")
	doc := d.upload("runbook.md", md)
	if doc.ID != 1 || doc.Type != "markdown" || doc.State != "extracting" || doc.UploadedBy != docsMember {
		t.Errorf("POST runbook.md = %+v", doc)
	}
	if got := d.settled(doc.ID); got.State != "indexed" || got.FailureReason != "" {
		t.Errorf("runbook.md settled as %+v, want indexed", got)
	}

	// Bytes that are no PDF: the child refuses them, the document fails
	// with its fixed reason, and the library keeps answering.
	bad := d.upload("broken.pdf", []byte("this is not a PDF file at all"))
	if got := d.settled(bad.ID); got.State != "failed" || got.FailureReason != "cannot be parsed" {
		t.Errorf("broken.pdf settled as %+v, want failed with %q", got, "cannot be parsed")
	}
	l := d.list()
	if len(l.Documents) != 2 || l.Usage.UsedBytes != int64(len(md))+int64(len("this is not a PDF file at all")) {
		t.Errorf("GET /api/documents after both = %+v", l)
	}
}

// searchHit is one hit of GET /api/documents/search.
type searchHit struct {
	DocumentID int64  `json:"document_id"`
	Name       string `json:"name"`
	Type       string `json:"type"`
	Page       int    `json:"page"`
	Section    string `json:"section"`
	Start      int    `json:"start"`
	End        int    `json:"end"`
	Snippet    []struct {
		Text string `json:"text"`
		Mark bool   `json:"mark"`
	} `json:"snippet"`
	Score float64 `json:"score"`
}

// search fetches GET /api/documents/search?q=q, failing unless it answers
// 200 with a hits list.
func (d *docsE2E) search(q string) []searchHit {
	d.t.Helper()
	target := "/api/documents/search?q=" + url.QueryEscape(q)
	res, body := d.do(http.MethodGet, target, nil)
	if res.StatusCode != http.StatusOK {
		d.t.Fatalf("GET %s: status %d, body %s; want 200", target, res.StatusCode, body)
	}
	var got struct {
		Hits []searchHit `json:"hits"`
	}
	if err := json.Unmarshal(body, &got); err != nil || got.Hits == nil {
		d.t.Fatalf("GET %s: body %s, want a hits list (error %v)", target, body, err)
	}
	return got.Hits
}

// hitOn returns the first hit on document id, if any.
func hitOn(hits []searchHit, id int64) (searchHit, bool) {
	for _, h := range hits {
		if h.DocumentID == id {
			return h, true
		}
	}
	return searchHit{}, false
}

// text reads GET /api/documents/{id}/text from its first page and returns
// the parts' text joined, failing unless it answers 200 with every part
// in that one answer.
func (d *docsE2E) text(id int64) string {
	d.t.Helper()
	target := "/api/documents/" + strconv.FormatInt(id, 10) + "/text"
	res, body := d.do(http.MethodGet, target, nil)
	if res.StatusCode != http.StatusOK {
		d.t.Fatalf("GET %s: status %d, body %s; want 200", target, res.StatusCode, body)
	}
	var got struct {
		Parts []struct {
			Page   int    `json:"page"`
			Offset int    `json:"offset"`
			Text   string `json:"text"`
		} `json:"parts"`
		Next *struct{} `json:"next"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		d.t.Fatalf("GET %s: body %s: %v", target, body, err)
	}
	if len(got.Parts) == 0 || got.Parts[0].Page != 1 || got.Parts[0].Offset != 0 || got.Next != nil {
		d.t.Fatalf("GET %s = %s, want parts from page 1 offset 0 and no next", target, body)
	}
	var b strings.Builder
	for _, p := range got.Parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// wordNS is the transitional WordprocessingML namespace.
const wordNS = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"

// makeHeadingDOCX returns a minimal DOCX: a paragraph styled with a
// "heading 1" style holding heading, then a body paragraph holding body.
// The style id is localized, as Word writes it in German, so only the
// style's w:name makes the heading (ADR 0010 §1). The archive holds only
// the parts the extractor reads: it has no _rels/.rels and is not a full
// OPC package Word would open.
func makeHeadingDOCX(t *testing.T, heading, body string) []byte {
	t.Helper()
	const xmlDecl = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`
	para := func(pPr, text string) string {
		return `<w:p>` + pPr + `<w:r><w:t xml:space="preserve">` + text + `</w:t></w:r></w:p>`
	}
	entries := []struct{ name, body string }{
		{"[Content_Types].xml", xmlDecl +
			`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
			`<Default Extension="xml" ContentType="application/xml"/>` +
			`<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>` +
			`<Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/>` +
			`</Types>`},
		{"word/styles.xml", xmlDecl + `<w:styles xmlns:w="` + wordNS + `">` +
			`<w:style w:type="paragraph" w:default="1" w:styleId="Standard"><w:name w:val="Normal"/></w:style>` +
			`<w:style w:type="paragraph" w:styleId="berschrift1"><w:name w:val="heading 1"/><w:basedOn w:val="Standard"/></w:style>` +
			`</w:styles>`},
		{"word/document.xml", xmlDecl + `<w:document xmlns:w="` + wordNS + `"><w:body>` +
			para(`<w:pPr><w:pStyle w:val="berschrift1"/></w:pPr>`, heading) +
			para("", body) +
			`</w:body></w:document>`},
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e.name)
		if err != nil {
			t.Fatalf("zip Create(%q): %v", e.name, err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatalf("zip Write(%q): %v", e.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip Close: %v", err)
	}
	return buf.Bytes()
}

// A Markdown and a DOCX document go through the real child and the
// doc.extract job to indexed, are found by search with their sections,
// read back unchanged, and a deleted one is no longer found (ADR 0010 §1,
// §3, §4 and §7).
func TestDocumentSearchEndToEnd(t *testing.T) {
	d := startDocsE2E(t)

	md := []byte("# Timeouts\nkeep the gateway client timeout at 8 s\n")
	runbook := d.upload("runbook.md", md)
	// The body holds characters the fold changes (ADR 0010 §3): the
	// ligature ﬁ and the Kangxi radical U+2F42 (NFKC, step 2), Adobe's
	// small caps U+F772 U+F775 U+F76E for "run" (step 3), đ (step 4) and
	// diacritics. Each must be found, and the text read back must keep it.
	const heading = "Rollback Überprüfung"
	const body = "Revert the canary \ufb01rst, then check café đường; see \u2f42 and \uf772\uf775\uf76e it."
	docx := d.upload("rollback.docx", makeHeadingDOCX(t, heading, body))
	if docx.Type != "docx" {
		t.Fatalf("POST rollback.docx = %+v, want type docx", docx)
	}
	for _, doc := range []docBody{runbook, docx} {
		if got := d.settled(doc.ID); got.State != "indexed" || got.ChunkCount < 1 {
			t.Fatalf("%s settled as %+v, want indexed with chunks", doc.Name, got)
		}
	}

	hits := d.search("gateway timeout")
	h, ok := hitOn(hits, runbook.ID)
	// The one chunk of runbook.md spans its whole page.
	if !ok || h.Name != "runbook.md" || h.Type != "markdown" || h.Page != 1 || h.Section != "Timeouts" ||
		h.Start != 0 || h.End != len(md) || h.Score <= 0 {
		t.Errorf("search %q = %+v, want a hit on runbook.md page 1 in section Timeouts, bytes 0 to %d, score > 0",
			"gateway timeout", hits, len(md))
	}
	if _, ok := hitOn(hits, docx.ID); ok {
		t.Errorf("search %q = %+v, want no hit on rollback.docx", "gateway timeout", hits)
	}
	marked := false
	for _, s := range h.Snippet {
		marked = marked || s.Mark
	}
	if !marked {
		t.Errorf("runbook.md hit snippet = %+v, want a marked segment", h.Snippet)
	}

	// The heading's word, and the words found only through the fold, as a
	// person types them.
	for _, q := range []string{"rollback", "duong", "first", "文", "run"} {
		qHits := d.search(q)
		dh, ok := hitOn(qHits, docx.ID)
		if !ok || dh.Type != "docx" || dh.Page != 1 || dh.Section != heading {
			t.Errorf("search %q = %+v, want a hit on rollback.docx in section %q", q, qHits, heading)
		}
		if _, ok := hitOn(qHits, runbook.ID); ok {
			t.Errorf("search %q = %+v, want no hit on runbook.md", q, qHits)
		}
	}

	if got, want := d.text(docx.ID), heading+"\n"+body; got != want {
		t.Errorf("rollback.docx text = %q, want %q", got, want)
	}

	// Delete removes the chunks of the hash (ADR 0010 §6).
	res, resBody := d.do(http.MethodDelete, "/api/documents/"+strconv.FormatInt(runbook.ID, 10),
		http.Header{"X-Csrf-Token": {d.csrf}})
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE runbook.md: status %d, body %s; want 204", res.StatusCode, resBody)
	}
	if hits := d.search("gateway timeout"); len(hits) != 0 {
		t.Errorf("search %q after deleting runbook.md = %+v, want no hits", "gateway timeout", hits)
	}
	if _, ok := hitOn(d.search("rollback"), docx.ID); !ok {
		t.Errorf("search %q after deleting runbook.md: no hit on rollback.docx", "rollback")
	}
}

// knowledgeStart gives a live document left extracting with no job, as the
// migration to indexed leaves one, a new doc.extract job before the
// scheduler runs (ADR 0010 §5).
func TestKnowledgeStartRequeuesDocuments(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	logger := slog.New(slog.DiscardHandler)
	db, err := sqlite.Open(ctx, sqlite.Options{Dir: dir, Logger: logger})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})
	repo := knowsqlite.NewDocuments(db)
	var id int64
	err = db.Write(ctx, func(ctx context.Context) error {
		var err error
		id, err = repo.Insert(ctx, knowledge.Document{
			Name: "a.md", Type: knowledge.TypeMarkdown, SizeBytes: 1, Hash: strings.Repeat("ab", 32),
			State: knowledge.StateExtracting, UploadedAt: time.Now(), UploadedBy: docsMember,
			UploadedByName: "Docs Example",
		})
		return err
	})
	if err != nil {
		t.Fatalf("seed document: %v", err)
	}

	cfg := e2eConfig(docsMember)
	cfg.DataDir = dir
	cfg.DocumentMaxFileBytes = 1 << 20
	cfg.DocumentMaxTotalBytes = 10 << 20
	sched := jobs.New(sqlite.NewJobStore(db), db, jobs.Options{Logger: logger})
	if _, err := knowledgeStarted(ctx, cfg, db, sched, logger); err != nil {
		t.Fatalf("knowledgeStarted: %v", err)
	}

	d, err := repo.Get(ctx, id)
	if err != nil {
		t.Fatalf("get document: %v", err)
	}
	if d.JobID <= 0 || d.State != knowledge.StateExtracting {
		t.Fatalf("doc = %+v, want extracting with a job", d)
	}
	row, ok, err := sched.Get(ctx, knowledge.KindExtract, d.JobID)
	if err != nil || !ok {
		t.Fatalf("job %d: ok=%v err=%v", d.JobID, ok, err)
	}
	if row.State != jobs.StateQueued {
		t.Errorf("job state = %s, want queued", row.State)
	}
}

func TestRunSweepsUploadsBeforeListening(t *testing.T) {
	keepDefaultLogger(t)
	dataDir := t.TempDir()

	// A file no document uses, and a temporary file of an upload a crash
	// cut short.
	orphan := strings.Repeat("ab", 32)
	orphanPath := filepath.Join(dataDir, "uploads", orphan[:2], orphan)
	tmpPath := filepath.Join(dataDir, "uploads", ".tmp", "upload-123")
	for _, p := range []string{orphanPath, tmpPath} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte("left behind"), 0o600); err != nil {
			t.Fatalf("plant %s: %v", p, err)
		}
	}

	env := envOf(map[string]string{
		"PUBLIC_URL":           "https://ops.example.test",
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       docsMember,
		"LISTEN_ADDR":          freeAddr(t),
		"DATA_DIR":             dataDir,
	})
	code, stdout, stderr := serveUntilHealthy(t, env)
	if code != 0 {
		t.Errorf("run() = %d, want 0 (stderr %q)", code, stderr.String())
	}
	for _, p := range []string{orphanPath, tmpPath} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s still there after start (Lstat error %v)", p, err)
		}
	}

	lines := jsonLines(t, stdout)
	sweptAt, listeningAt := lineIndex(lines, "uploads swept"), lineIndex(lines, "listening")
	if sweptAt < 0 || listeningAt < 0 || sweptAt > listeningAt {
		t.Errorf("uploads swept at line %d, listening at line %d: want the sweep before listening; stdout %s",
			sweptAt, listeningAt, stdout.String())
	}
	if requeuedAt := lineIndex(lines, "jobs requeued"); requeuedAt > sweptAt {
		t.Errorf("jobs requeued at line %d, uploads swept at line %d: want the requeue first", requeuedAt, sweptAt)
	}
}

func TestRunSweepFailureExits(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	keepDefaultLogger(t)
	dataDir := t.TempDir()
	// A <hh> directory the sweep cannot read.
	locked := filepath.Join(dataDir, "uploads", "ab")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) }) //nolint:gosec // G302: the directory's own mode, restored

	env := envOf(map[string]string{
		"PUBLIC_URL":           "https://ops.example.test",
		"GOOGLE_CLIENT_ID":     "123-abc.apps.googleusercontent.example",
		"GOOGLE_CLIENT_SECRET": "example-client-secret-value",
		"ALLOWED_EMAILS":       docsMember,
		"LISTEN_ADDR":          freeAddr(t),
		"DATA_DIR":             dataDir,
	})
	// The deadline only bounds a run that wrongly starts serving.
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	if code := run(ctx, nil, env, nil, &stdout, &stderr); code != 1 {
		t.Fatalf("run() = %d, want 1 (stdout %q)", code, stdout.String())
	}
	lines := jsonLines(t, &stdout)
	l, ok := findLine(lines, "upload sweep failed")
	if !ok || l["level"] != "ERROR" {
		t.Fatalf("no ERROR %q line in stdout: %q", "upload sweep failed", stdout.String())
	}
	for _, msg := range []string{"uploads swept", "listening"} {
		if _, ok := findLine(lines, msg); ok {
			t.Errorf("unexpected %q line in stdout: %q", msg, stdout.String())
		}
	}
}
