package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anyproto/any-sync/app/logger"
	"github.com/labstack/echo/v4"

	"github.com/anyproto/any-sync-sdk/space"

	"github.com/anyproto/any/internal/api"
)

// deriveBao gives the account a derived bao space. The server creates
// none, so a test derives it through the SDK.
func deriveBao(t testing.TB, d *deps) string {
	t.Helper()
	def, ok := d.derivedSpaceForUse("bao")
	if !ok {
		t.Fatal("no bao entry in the derived-space registry")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sp, err := d.sdk.Spaces().Derive(ctx, space.DeriveRequest{Seed: []byte(def.Seed), Name: def.Name})
	if err != nil {
		t.Fatalf("derive bao: %v", err)
	}
	if sp.Id() != def.SpaceId {
		t.Fatalf("derived %s, registry resolves %s", sp.Id(), def.SpaceId)
	}
	return sp.Id()
}

// waitAnySpaceType polls the space's row until it carries want.
func waitAnySpaceType(t *testing.T, e http.Handler, spaceId, want string) api.SpaceInfo {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		got := spaceRowOf(t, e, spaceId)
		if got.AnySpaceType == want {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("row of %s never carried anySpaceType %q: %+v", spaceId, want, got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// sdkRowOf reads the space's row from the SDK.
func sdkRowOf(t *testing.T, d *deps, spaceId string) space.SpaceInfo {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := d.sdk.Spaces().List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Id == spaceId {
			return row
		}
	}
	t.Fatalf("no row of %s", spaceId)
	return space.SpaceInfo{}
}

func spaceRowOf(t *testing.T, e http.Handler, spaceId string) api.SpaceInfo {
	t.Helper()
	rec := doJSON(t, e, http.MethodGet, "/v1/spaces/"+spaceId, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /v1/spaces/%s: %d %s", spaceId, rec.Code, rec.Body.String())
	}
	var info api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	return info
}

// A space is created for a use with no network: the reply, the space
// and the list carry it. A space created without one carries none.
func TestSpaces_AnySpaceType(t *testing.T) {
	_, e := offlineDeps(t)
	postAuth(t, e, `{}`)

	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"Bao","anySpaceType":"bao"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var bao api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &bao); err != nil || bao.AnySpaceType != "bao" || bao.Derived {
		t.Fatalf("create reply: %v %s", err, rec.Body.String())
	}
	if got := spaceRowOf(t, e, bao.Id); got.AnySpaceType != "bao" || got.SpaceType != space.SpaceTypeAny {
		t.Fatalf("space row: %+v", got)
	}

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"Plain"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create plain: %d %s", rec.Code, rec.Body.String())
	}
	var plain api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &plain); err != nil || plain.AnySpaceType != "" {
		t.Fatalf("plain create reply: %v %s", err, rec.Body.String())
	}

	rec = doJSON(t, e, http.MethodGet, "/v1/spaces", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	var list api.SpaceListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	marked := map[string]string{}
	for _, row := range list.Spaces {
		marked[row.Id] = row.AnySpaceType
	}
	if marked[bao.Id] != "bao" || marked[plain.Id] != "" {
		t.Fatalf("list rows: %v", marked)
	}

	// A client's setting on the space leaves it, and is the only key
	// of the space's settings.
	rec = doJSON(t, e, http.MethodPatch, "/v1/spaces/"+bao.Id+"/settings", `{"set":{"pinned":true}}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("settings patch: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, e, http.MethodGet, "/v1/spaces", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, row := range list.Spaces {
		if row.Id != bao.Id {
			continue
		}
		if row.AnySpaceType != "bao" || len(row.Settings) != 1 || row.Settings["pinned"] != true {
			t.Fatalf("row after a settings patch: %+v", row)
		}
	}

	// The raw rows carry it under settings, and a query filters on it.
	rec = doJSON(t, e, http.MethodPost, "/v1/spaces/query", `{"filter":{"settings.anySpaceType":"bao"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("query: %d %s", rec.Code, rec.Body.String())
	}
	var found api.QueryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &found); err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Id       string `json:"id"`
		Settings struct {
			AnySpaceType string `json:"anySpaceType"`
		} `json:"settings"`
	}
	if len(found.Records) != 1 || json.Unmarshal(found.Records[0], &raw) != nil || raw.Id != bao.Id || raw.Settings.AnySpaceType != "bao" {
		t.Fatalf("query rows: %s", rec.Body.String())
	}

	rec = doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"x","anySpaceType":"`+strings.Repeat("a", 64)+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("a 64-character anySpaceType: %d %s", rec.Code, rec.Body.String())
	}
	for _, bad := range []string{"Bao", "bao space", "-bao", "b/ao", strings.Repeat("a", 65)} {
		rec = doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"x","anySpaceType":`+strconv.Quote(bad)+`}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("anySpaceType %q: %d %s", bad, rec.Code, rec.Body.String())
		}
		assertErrorCode(t, rec, "request.invalid_field")
	}
}

// A derived bao space that appears on a running account becomes its
// agent space with no client call: the row takes the use, keeps the
// client's settings and stays permanent, and the account has one such
// row across a restart.
func TestDerived_ServerMarksTheAgentSpace(t *testing.T) {
	d, e := offlineDeps(t)
	created := postAuth(t, e, `{}`)
	baoId := deriveBao(t, d)

	if got := waitAnySpaceType(t, e, baoId, "bao"); !got.Derived {
		t.Fatalf("the derived space: %+v", got)
	}
	rec := doJSON(t, e, http.MethodPatch, "/v1/spaces/"+baoId+"/settings", `{"set":{"pinned":true}}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("settings patch: %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, e, http.MethodDelete, "/v1/spaces/"+baoId, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete of a derived space: %d %s", rec.Code, rec.Body.String())
	}
	assertErrorCode(t, rec, "space.derived_undeletable")

	d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
	postAuth(t, e, `{"mnemonic":`+strconv.Quote(created.Mnemonic)+`}`)
	waitAuthorized(t, e, created.AccountId)

	got := spaceRowOf(t, e, baoId)
	if got.AnySpaceType != "bao" || !got.Derived || got.Status != api.SpaceStatusActive {
		t.Fatalf("the derived space after the account reopened: %+v", got)
	}
	if len(got.Settings) != 1 || got.Settings["pinned"] != true {
		t.Fatalf("settings of the marked space: %+v", got.Settings)
	}
	rec = doJSON(t, e, http.MethodGet, "/v1/spaces", "")
	var list api.SpaceListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("list: %v %s", err, rec.Body.String())
	}
	marked := 0
	for _, row := range list.Spaces {
		if row.AnySpaceType == "bao" {
			marked++
		}
	}
	if marked != 1 {
		t.Fatalf("%d rows carry the use, want 1: %+v", marked, list.Spaces)
	}
}

// A derived bao space the account holds without the use, as an earlier
// installation left it, takes the use when the account's work starts,
// with no change of the space list to prompt it.
func TestDerived_MarkedAtAccountStart(t *testing.T) {
	d, e := offlineDeps(t)
	postAuth(t, e, `{}`)

	// With the engine's context cancelled nothing marks the row.
	d.cancelEngine()
	baoId := deriveBao(t, d)
	if row := sdkRowOf(t, d, baoId); row.AnySpaceType != "" || !row.Derived {
		t.Fatalf("the derived space before the start: %+v", row)
	}

	// The derive leaves the row changing for a moment; the start must
	// mark it once the list is quiet.
	var lastChange atomic.Int64
	lastChange.Store(time.Now().UnixNano())
	stopProbe := d.sdk.Spaces().Subscribe(func(space.SpaceListEvent) {
		lastChange.Store(time.Now().UnixNano())
	})
	quietBy := time.Now().Add(30 * time.Second)
	for time.Since(time.Unix(0, lastChange.Load())) < 500*time.Millisecond {
		if time.Now().After(quietBy) {
			t.Fatal("the space list never went quiet")
		}
		time.Sleep(50 * time.Millisecond)
	}
	stopProbe()
	if row := sdkRowOf(t, d, baoId); row.AnySpaceType != "" {
		t.Fatalf("the derived space before the start: %+v", row)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchDerivedSpaces(ctx, d.sdk, d.derived)
	}()
	defer func() {
		cancel()
		<-done
	}()
	deadline := time.Now().Add(30 * time.Second)
	for sdkRowOf(t, d, baoId).AnySpaceType != "bao" {
		if time.Now().After(deadline) {
			t.Fatalf("the derived space was never marked: %+v", sdkRowOf(t, d, baoId))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A derived bao space whose row appears while the account runs, as a
// row another device wrote does, takes the use then.
func TestDerived_MarkedWhenTheRowAppears(t *testing.T) {
	d, e := offlineDeps(t)
	postAuth(t, e, `{}`)

	// Only the watch started here marks; it has no row to mark yet.
	d.cancelEngine()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchDerivedSpaces(ctx, d.sdk, d.derived)
	}()
	defer func() {
		cancel()
		<-done
	}()
	// Lets the watch finish its pass at the start.
	time.Sleep(300 * time.Millisecond)

	baoId := deriveBao(t, d)
	deadline := time.Now().Add(30 * time.Second)
	for sdkRowOf(t, d, baoId).AnySpaceType != "bao" {
		if time.Now().After(deadline) {
			t.Fatalf("the derived space was never marked: %+v", sdkRowOf(t, d, baoId))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The id of a derived space the account does not hold is refused by
// the delete too, and no row is written for it.
func TestDerived_DeleteRefusedWithoutARow(t *testing.T) {
	d, e := offlineDeps(t)
	postAuth(t, e, `{}`)
	def, ok := d.derivedSpaceForUse("bao")
	if !ok {
		t.Fatal("no bao entry in the derived-space registry")
	}

	rec := doJSON(t, e, http.MethodDelete, "/v1/spaces/"+def.SpaceId, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete of a derived id with no row: %d %s", rec.Code, rec.Body.String())
	}
	assertErrorCode(t, rec, "space.derived_undeletable")

	rec = doJSON(t, e, http.MethodGet, "/v1/spaces?status=all", "")
	var list api.SpaceListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("list: %v %s", err, rec.Body.String())
	}
	for _, row := range list.Spaces {
		if row.Id == def.SpaceId {
			t.Fatalf("the refused delete left a row: %+v", row)
		}
	}
}

// An account that holds a derived bao space gets no second agent
// space: the create marks the row itself, is refused and names the
// derived space.
func TestDerived_CreateRefusedWhileHeld(t *testing.T) {
	d, e := offlineDeps(t)
	postAuth(t, e, `{}`)

	// With the engine's context cancelled only the create marks the
	// row.
	d.cancelEngine()
	baoId := deriveBao(t, d)
	if row := sdkRowOf(t, d, baoId); row.AnySpaceType != "" {
		t.Fatalf("the derived space before the create: %+v", row)
	}
	rec := createDirect(t, d, e, context.Background(), `{"name":"Bao","anySpaceType":"bao"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("create next to a derived bao space: %d %s", rec.Code, rec.Body.String())
	}
	assertErrorCode(t, rec, "space.derived_exists")
	var env struct {
		Error struct {
			Details struct {
				SpaceId string `json:"spaceId"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error.Details.SpaceId != baoId {
		t.Fatalf("refusal details: %v %s", err, rec.Body.String())
	}
	if row := sdkRowOf(t, d, baoId); row.AnySpaceType != "bao" {
		t.Fatalf("the derived space after the refused create: %+v", row)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := d.sdk.Spaces().List(ctx)
	if err != nil || len(rows) != 1 || rows[0].Id != baoId {
		t.Fatalf("spaces after the refused create: %v %+v", err, rows)
	}

	// Another use is no business of the derived space.
	if rec = createDirect(t, d, e, context.Background(), `{"name":"Notes","anySpaceType":"notes"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create for another use: %d %s", rec.Code, rec.Body.String())
	}
}

// A derived bao space whose row carries another use keeps it, and the
// account creates its agent space as a regular one.
func TestDerived_KeepsAnotherUse(t *testing.T) {
	d, e := offlineDeps(t)
	created := postAuth(t, e, `{}`)

	d.cancelEngine()
	baoId := deriveBao(t, d)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := d.sdk.Spaces().SetAnySpaceType(ctx, baoId, "notes"); err != nil {
		t.Fatalf("set another use: %v", err)
	}

	d.teardownEngine(logger.NewNamed("test"), api.SubscribeClosedServerShutdown)
	postAuth(t, e, `{"mnemonic":`+strconv.Quote(created.Mnemonic)+`}`)
	waitAuthorized(t, e, created.AccountId)

	rec := doJSON(t, e, http.MethodPost, "/v1/spaces", `{"name":"Bao","anySpaceType":"bao"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var bao api.SpaceInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &bao); err != nil || bao.AnySpaceType != "bao" || bao.Derived {
		t.Fatalf("create reply: %v %s", err, rec.Body.String())
	}
	if got := spaceRowOf(t, e, baoId); got.AnySpaceType != "notes" {
		t.Fatalf("the derived space: %+v", got)
	}
}

// stubSpaces answers SetAnySpaceType with a fixed error.
type stubSpaces struct {
	space.Service
	err error
}

func (s stubSpaces) SetAnySpaceType(context.Context, string, string) error { return s.err }

// The mark holds when the SDK took it, is skipped for a row that is
// missing, deleted or carries another use, and fails on any other error.
func TestMarkDerivedSpace_Errors(t *testing.T) {
	boom := errors.New("boom")
	def := resolvedDerivedSpace{derivedSpaceDef: derivedSpaceDef{Name: "bao", AnySpaceType: "bao"}, SpaceId: "id"}
	for name, tc := range map[string]struct {
		err     error
		marked  bool
		wantErr error
	}{
		"written or already there": {nil, true, nil},
		"no row":                   {space.ErrSpaceUnknown, false, nil},
		"deleted row":              {fmt.Errorf("set: %w", space.ErrSpaceDeleted), false, nil},
		"another use":              {space.ErrAnySpaceTypeSet, false, nil},
		"anything else":            {boom, false, boom},
		"cancelled":                {context.Canceled, false, context.Canceled},
	} {
		marked, err := markDerivedSpace(context.Background(), stubSpaces{err: tc.err}, def)
		if marked != tc.marked || !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
			t.Errorf("%s: marked %v err %v, want %v %v", name, marked, err, tc.marked, tc.wantErr)
		}
	}
}

// createDirect calls the create handler past the engine's request
// gate, which is closed once the engine's context is cancelled.
func createDirect(t *testing.T, d *deps, e *echo.Echo, ctx context.Context, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/spaces", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	if err := d.spaceCreate(e.NewContext(req, rec)); err != nil {
		t.Fatalf("create %s: %v", body, err)
	}
	return rec
}

// A derived bao row that carries a tombstone is no agent space: it is
// left without the use, and the account creates a regular one.
func TestDerived_DeletedRowIsLeftAlone(t *testing.T) {
	d, e := offlineDeps(t)
	postAuth(t, e, `{}`)
	def, ok := d.derivedSpaceForUse("bao")
	if !ok {
		t.Fatal("no bao entry in the derived-space registry")
	}
	// Nothing marks the row before it is deleted.
	d.cancelEngine()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// A row for the id that lacks the derived flag takes a tombstone,
	// as rows written before derived spaces were permanent could.
	if err := d.sdk.Spaces().Track(ctx, def.SpaceId); err != nil {
		t.Fatal(err)
	}
	if err := d.sdk.Spaces().Delete(ctx, def.SpaceId); err != nil {
		t.Fatalf("tombstone the row: %v", err)
	}
	if row := sdkRowOf(t, d, def.SpaceId); row.Status != space.StatusDeleted || row.AnySpaceType != "" {
		t.Fatalf("the row is no unmarked tombstone: %+v", row)
	}

	if marked, err := markDerivedSpace(ctx, d.sdk.Spaces(), def); marked || err != nil {
		t.Fatalf("mark of a deleted row: %v %v", marked, err)
	}
	if marked, err := claimDerivedSpace(ctx, d.sdk.Spaces(), def); marked || err != nil {
		t.Fatalf("claim of a deleted row: %v %v", marked, err)
	}
	rec := createDirect(t, d, e, ctx, `{"name":"Bao","anySpaceType":"bao"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create next to a deleted derived row: %d %s", rec.Code, rec.Body.String())
	}
	if row := sdkRowOf(t, d, def.SpaceId); row.AnySpaceType != "" || row.Status != space.StatusDeleted {
		t.Fatalf("the deleted row afterwards: %+v", row)
	}
}

// listFails answers List with a fixed error and fails the test on a
// mark: a list that could not be read is no ground for one.
type listFails struct {
	space.Service
	t   *testing.T
	err error
}

func (s listFails) List(context.Context) ([]space.SpaceInfo, error) { return nil, s.err }

func (s listFails) SetAnySpaceType(context.Context, string, string) error {
	s.t.Error("mark after a failed list")
	return nil
}

// rowUnreadable lists the derived row and answers its mark as the SDK
// answers a row it failed to read.
type rowUnreadable struct {
	space.Service
	row space.SpaceInfo
}

func (s rowUnreadable) List(context.Context) ([]space.SpaceInfo, error) {
	return []space.SpaceInfo{s.row}, nil
}

func (s rowUnreadable) SetAnySpaceType(context.Context, string, string) error {
	return space.ErrSpaceUnknown
}

// The create's check never takes a failed read for an account without
// the derived space.
func TestClaimDerivedSpace_ReadFailures(t *testing.T) {
	def := resolvedDerivedSpace{derivedSpaceDef: derivedSpaceDef{Name: "bao", AnySpaceType: "bao"}, SpaceId: "id"}
	boom := errors.New("boom")
	if marked, err := claimDerivedSpace(context.Background(), listFails{t: t, err: boom}, def); marked || !errors.Is(err, boom) {
		t.Fatalf("a failed list: %v %v", marked, err)
	}
	row := space.SpaceInfo{Id: "id", Status: space.StatusActive, Derived: true}
	if marked, err := claimDerivedSpace(context.Background(), rowUnreadable{row: row}, def); marked || err == nil {
		t.Fatalf("a listed row the mark could not read: %v %v", marked, err)
	}
}

// A create whose check of the derived space fails creates nothing and
// reports the failure.
func TestDerived_CreateFailsWhenTheCheckFails(t *testing.T) {
	d, e := offlineDeps(t)
	postAuth(t, e, `{}`)
	d.cancelEngine()
	baoId := deriveBao(t, d)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := createDirect(t, d, e, ctx, `{"name":"Bao","anySpaceType":"bao"}`)
	if rec.Code < http.StatusInternalServerError {
		t.Fatalf("create with a failing check: %d %s", rec.Code, rec.Body.String())
	}
	rows, err := d.sdk.Spaces().List(context.Background())
	if err != nil || len(rows) != 1 || rows[0].Id != baoId {
		t.Fatalf("spaces after the failed create: %v %+v", err, rows)
	}
}
