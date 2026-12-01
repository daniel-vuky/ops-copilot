package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// projectBody is the project JSON of the /api/projects routes.
type projectBody struct {
	ID             int64    `json:"id"`
	Name           string   `json:"name"`
	Builtin        bool     `json:"builtin"`
	NewRelicApps   []string `json:"newrelic_apps"`
	ResourceGroups []string `json:"resource_groups"`
	Repositories   []string `json:"repositories"`
	Recipients     []string `json:"recipients"`
}

// projectError is the error envelope of the /api/projects routes, with
// the field and entry it adds (ADR 0012 §4).
type projectError struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Field   string `json:"field"`
		Entry   string `json:"entry"`
	} `json:"error"`
}

// project decodes a project answer that must have the given status.
func (b *stackBrowser) project(what string, method, path string, v any, status int) projectBody {
	b.t.Helper()
	res, body := b.call(method, path, v)
	b.want(what, res, body, status, "")
	var p projectBody
	if err := json.Unmarshal(body, &p); err != nil {
		b.t.Fatalf("%s: body %s: %v", what, body, err)
	}
	return p
}

// projectRefusal sends method path with v and returns its error envelope,
// failing unless it answers status with code.
func (b *stackBrowser) projectRefusal(what string, method, path string, v any, status int, code string) projectError {
	b.t.Helper()
	res, body := b.call(method, path, v)
	b.want(what, res, body, status, code)
	var e projectError
	if err := json.Unmarshal(body, &e); err != nil {
		b.t.Fatalf("%s: body %s: %v", what, body, err)
	}
	return e
}

// TestProjectsEndToEnd drives the projects of ADR 0012 §1–§4 through the
// whole stack: a member creates a project and is refused its repositories
// and recipients; an admin sets them; a recipient the mail-recipient check
// refuses (ADR 0012 §3) answers 400 naming it, and the stored list is
// unchanged.
func TestProjectsEndToEnd(t *testing.T) {
	s := startStackE2E(t)
	member := s.signedIn(stackMember)
	admin := s.signedIn(stackAdmin)

	created := member.project("member POST /api/projects", http.MethodPost, "/api/projects", map[string]any{
		"name":            "Payments",
		"newrelic_apps":   []string{"pay-api", " pay-worker "},
		"resource_groups": []string{"rg-pay"},
	}, http.StatusCreated)
	if created.Name != "Payments" || !slices.Equal(created.NewRelicApps, []string{"pay-api", "pay-worker"}) ||
		!slices.Equal(created.ResourceGroups, []string{"rg-pay"}) || created.Builtin {
		t.Fatalf("created project %+v, want Payments with its trimmed lists", created)
	}
	path := "/api/projects/" + strconv.FormatInt(created.ID, 10)

	member.projectRefusal("member PUT repositories", http.MethodPut, path+"/repositories",
		map[string]any{"repositories": []string{"acme/pay"}}, http.StatusForbidden, "forbidden")
	member.projectRefusal("member PUT recipients", http.MethodPut, path+"/recipients",
		map[string]any{"recipients": []string{stackMember}}, http.StatusForbidden, "forbidden")

	withRepos := admin.project("admin PUT repositories", http.MethodPut, path+"/repositories",
		map[string]any{"repositories": []string{"acme/pay", "acme/pay-infra"}}, http.StatusOK)
	if !slices.Equal(withRepos.Repositories, []string{"acme/pay", "acme/pay-infra"}) {
		t.Fatalf("repositories after admin PUT: %v", withRepos.Repositories)
	}
	// An allowlisted email and a person of an allowlisted domain may
	// receive reports; emails are stored normalised.
	oncall := "oncall@" + stackMailDomain
	withMail := admin.project("admin PUT recipients", http.MethodPut, path+"/recipients",
		map[string]any{"recipients": []string{strings.ToUpper(stackMember), oncall}}, http.StatusOK)
	if !slices.Equal(withMail.Recipients, []string{stackMember, oncall}) {
		t.Fatalf("recipients after admin PUT: %v, want %v", withMail.Recipients, []string{stackMember, oncall})
	}

	const outsider = "outsider@elsewhere.example.test"
	e := admin.projectRefusal("admin PUT a non-allowlisted recipient", http.MethodPut, path+"/recipients",
		map[string]any{"recipients": []string{stackMember, outsider}}, http.StatusBadRequest, "bad_request")
	if e.Error.Field != "recipients" || e.Error.Entry != outsider || !strings.Contains(e.Error.Message, outsider) {
		t.Errorf("refused recipient: %+v, want field recipients and entry and message naming %s", e.Error, outsider)
	}

	// The member reads every list, unchanged by the refused write.
	got := member.project("member GET project", http.MethodGet, path, nil, http.StatusOK)
	if !slices.Equal(got.Repositories, withRepos.Repositories) || !slices.Equal(got.Recipients, withMail.Recipients) {
		t.Errorf("project after the refusal: repositories %v, recipients %v; want %v and %v",
			got.Repositories, got.Recipients, withRepos.Repositories, withMail.Recipients)
	}

	res, body := member.call(http.MethodGet, "/api/projects", nil)
	member.want("member GET /api/projects", res, body, http.StatusOK, "")
	var list struct {
		Projects []projectBody `json:"projects"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("GET /api/projects: body %s: %v", body, err)
	}
	if len(list.Projects) != 2 || !list.Projects[0].Builtin || list.Projects[0].Name != "Unassigned" ||
		list.Projects[1].ID != created.ID {
		t.Errorf("GET /api/projects: %s, want Unassigned then Payments", body)
	}

	logs := s.stopAndLogs()
	if strings.Contains(logs, outsider) {
		t.Errorf("the logs hold the refused recipient: %s", logs)
	}
}
