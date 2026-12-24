package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/anyproto/any-sync-sdk/space"
	"github.com/labstack/echo/v4"
	"go.uber.org/zap"

	"github.com/anyproto/any/internal/api"
)

const (
	// maxKeyRequestText is the length of a name and a title, in characters.
	maxKeyRequestText = 100
	// maxWantedSpaces is how many uses one request may name.
	maxWantedSpaces = 10
	// keyAnswerTimeout bounds the look into the key's spaces. Opening one may
	// wait for the network, and the reply with the key comes only once.
	keyAnswerTimeout = 3 * time.Second
)

func registerKeyRequestRoutes(g *echo.Group, d *deps) {
	g.POST("/key-requests", d.keyRequestCreate)
	g.GET("/key-requests", d.keyRequestList)
	g.PUT("/key-requests/:id", d.keyRequestAnswer)
	g.POST("/key-requests/:id/collect", d.keyRequestCollect)
}

// keyRequestCreate handles POST /v1/key-requests. The body is not strict: a
// newer tool may say more. No @Accept, as on childRemoveMembers.
//
//	@Summary		Ask the user for a key
//	@Description	Needs no token. The user sees the request with its code, chooses the spaces and allows or denies it; the tool collects the answer with the secret. Sent with a limited key, it asks for more spaces for that key. The request ends after 5 minutes, and when the account closes. Unknown fields are ignored.
//	@Tags			keys
//	@Produce		json
//	@Param			body	body		api.KeyRequestCreate	true	"Who asks, and what it needs a space for"
//	@Success		201		{object}	api.KeyRequestCreated
//	@Failure		400		{object}	api.ErrorEnvelope
//	@Failure		401		{object}	api.ErrorEnvelope	"auth.required — no account is open; token.invalid — the key sent has ended"
//	@Failure		403		{object}	api.ErrorEnvelope	"request.from_web_page — the call has an Origin header; token.forbidden — the key sent is of another app"
//	@Failure		429		{object}	api.ErrorEnvelope	"key_request.too_many — 5 requests wait for an answer"
//	@Router			/key-requests [post]
func (d *deps) keyRequestCreate(c echo.Context) error {
	if c.Request().Header.Get(echo.HeaderOrigin) != "" {
		return writeError(c, http.StatusForbidden, api.ErrFromWebPage, "a web page cannot ask for a key", nil)
	}
	body, ok := bindBody[api.KeyRequestCreate](c)
	if !ok {
		return nil
	}
	if errResp, done := checkKeyRequest(c, body); done {
		return errResp
	}
	req := api.KeyRequest{App: body.App, Name: body.Name, Spaces: append([]api.WantedSpace{}, body.Spaces...)}
	if key := limitedKey(c); key != nil {
		if key.App != body.App {
			return tokenForbidden(c, "the key belongs to another app")
		}
		req.KeyId = key.Id
	}
	out, err := d.keys.Load().request(req)
	if err != nil {
		return keyRequestError(c, err)
	}
	authLog.Info("key requested", zap.String("id", out.Id), zap.String("app", req.App), zap.String("keyId", req.KeyId))
	d.eventsHub().publish(api.Event{
		Type:   api.EventKeyRequestCreated,
		Scope:  api.EventScopeDevice,
		Sender: &api.EventSender{Identity: d.account, Self: true},
	})
	return c.JSON(http.StatusCreated, out)
}

// checkKeyRequest refuses what the owner could not judge: words that do not
// show as they are, and a use that is not the tool's own.
func checkKeyRequest(c echo.Context, body *api.KeyRequestCreate) (error, bool) {
	if errResp, done := checkApp(c, body.App); done {
		return errResp, done
	}
	const text = "must be one line of at most 100 characters, without control characters"
	if !plainText(body.Name) {
		return invalidField(c, "name", "name "+text)
	}
	if len(body.Spaces) > maxWantedSpaces {
		return invalidField(c, "spaces", fmt.Sprintf("at most %d spaces", maxWantedSpaces))
	}
	prefix := "app:" + body.App + "/"
	for i, want := range body.Spaces {
		field := fmt.Sprintf("spaces[%d]", i)
		use, own := strings.CutPrefix(want.Bundle, prefix)
		if !own || !appSlugRe.MatchString(use) {
			return invalidField(c, field+".bundle", "bundle must be "+prefix+"<use>, and the use is written like an app")
		}
		if slices.ContainsFunc(body.Spaces[:i], func(other api.WantedSpace) bool { return other.Bundle == want.Bundle }) {
			return invalidField(c, field+".bundle", "the bundle is named twice")
		}
		if !plainText(want.Title) {
			return invalidField(c, field+".title", "title "+text)
		}
		if !slices.Contains(keyLevels, want.Access) {
			return invalidField(c, field+".access", `access must be "read" or "write"`)
		}
	}
	return nil, false
}

// plainText reports whether the text shows as it is: nothing in it moves the
// cursor, breaks the line or turns the direction. The two joiners are letters'
// and emoji's own.
func plainText(text string) bool {
	return strings.TrimSpace(text) != "" && utf8.RuneCountInString(text) <= maxKeyRequestText &&
		!strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsGraphic(r) && r != '\u200c' && r != '\u200d' })
}

// keyRequestList handles GET /v1/key-requests.
//
//	@Summary		List the requests for a key that wait for an answer
//	@Description	Oldest first. `name`, `app` and `title` are the tool's own words, not verified.
//	@Tags			keys
//	@Produce		json
//	@Param			X-Any-Control-Token	header		string	false	"managed servers: the control token"
//	@Success		200					{object}	api.KeyRequestListResponse
//	@Failure		401					{object}	api.ErrorEnvelope
//	@Failure		403					{object}	api.ErrorEnvelope
//	@Router			/key-requests [get]
func (d *deps) keyRequestList(c echo.Context) error {
	return c.JSON(http.StatusOK, api.KeyRequestListResponse{Requests: d.keys.Load().waitingRequests()})
}

// keyRequestAnswer handles PUT /v1/key-requests/:id. No @Accept, as on
// childRemoveMembers.
//
//	@Summary		Allow or deny a request for a key
//	@Description	The key opens what the answer names, not what the tool asked for; without spaces, only those the tool creates. A request is answered once.
//	@Tags			keys
//	@Produce		json
//	@Param			X-Any-Control-Token	header	string					false	"managed servers: the control token"
//	@Param			id					path	string					true	"Request id"
//	@Param			body				body	api.KeyRequestAnswer	true	"The decision, and the spaces"
//	@Success		204
//	@Failure		400	{object}	api.ErrorEnvelope
//	@Failure		401	{object}	api.ErrorEnvelope
//	@Failure		403	{object}	api.ErrorEnvelope
//	@Failure		404	{object}	api.ErrorEnvelope	"key_request.not_found — it has ended or has its answer; space.not_found"
//	@Router			/key-requests/{id} [put]
func (d *deps) keyRequestAnswer(c echo.Context) error {
	answer, ok := bindBodyStrict[api.KeyRequestAnswer](c, "")
	if !ok {
		return nil
	}
	id, keys := c.Param("id"), d.keys.Load()
	waiting := keys.waitingRequests()
	i := slices.IndexFunc(waiting, func(r api.KeyRequest) bool { return r.Id == id })
	if i < 0 {
		return keyRequestError(c, errKeyRequestNotFound)
	}
	if errResp, done := d.checkKeyRequestAnswer(c, answer, waiting[i].Spaces); done {
		return errResp
	}
	if err := keys.answerRequest(id, answer); err != nil {
		return keyRequestError(c, err)
	}
	authLog.Info("key request answered", zap.String("id", id), zap.String("decision", answer.Decision))
	return c.NoContent(http.StatusNoContent)
}

func (d *deps) checkKeyRequestAnswer(c echo.Context, answer *api.KeyRequestAnswer, wanted []api.WantedSpace) (error, bool) {
	switch answer.Decision {
	case api.KeyRequestDeny:
		return nil, false
	case api.KeyRequestAllow:
	default:
		return invalidField(c, "decision", `decision must be "allow" or "deny"`)
	}
	access := api.KeyAccess{AllSpaces: answer.AllSpaces}
	for i, chosen := range answer.Spaces {
		access.Spaces = append(access.Spaces, chosen.KeySpace)
		for _, bundle := range chosen.Bundles {
			if !slices.ContainsFunc(wanted, func(want api.WantedSpace) bool { return want.Bundle == bundle }) {
				return invalidField(c, fmt.Sprintf("spaces[%d].bundles", i), "the request names no such bundle")
			}
		}
	}
	return d.checkKeyAccess(c, access)
}

// keyRequestCollect handles POST /v1/key-requests/:id/collect. No @Accept, as
// on childRemoveMembers.
//
//	@Summary		Collect the answer to a request for a key
//	@Description	Needs no token but the secret of the request. While the user has not answered, the reply is `waiting` alone. Once allowed, it has the key, once: the request is over then.
//	@Tags			keys
//	@Produce		json
//	@Param			id		path		string					true	"Request id"
//	@Param			body	body		api.KeyCollectRequest	true	"The secret of the request"
//	@Success		200		{object}	api.KeyCollectResponse
//	@Failure		400		{object}	api.ErrorEnvelope
//	@Failure		401		{object}	api.ErrorEnvelope
//	@Failure		403		{object}	api.ErrorEnvelope	"key_request.denied"
//	@Failure		404		{object}	api.ErrorEnvelope	"key_request.not_found — it has ended or was collected, or the secret is wrong"
//	@Router			/key-requests/{id}/collect [post]
func (d *deps) keyRequestCollect(c echo.Context) error {
	req, ok := bindBody[api.KeyCollectRequest](c)
	if !ok {
		return nil
	}
	ctx, id := c.Request().Context(), c.Param("id")
	text, rec, err := d.keys.Load().collectRequest(ctx, id, req.Secret)
	if err != nil {
		return keyRequestError(c, err)
	}
	if rec == nil {
		return c.JSON(http.StatusOK, api.KeyCollectResponse{Status: api.KeyRequestWaiting})
	}
	authLog.Info("key request collected", zap.String("id", id), zap.String("app", rec.App), zap.String("keyId", rec.Id))
	return c.JSON(http.StatusOK, api.KeyCollectResponse{Status: api.KeyRequestAllowed, Key: text, KeyMeResponse: d.keyAnswer(ctx, *rec)})
}

func keyRequestError(c echo.Context, err error) error {
	switch {
	case errors.Is(err, errKeyRequestNotFound):
		return writeError(c, http.StatusNotFound, api.ErrKeyRequestNotFound,
			"the request has ended, was answered or collected, or the secret is wrong", nil)
	case errors.Is(err, errKeyRequestDenied):
		return writeError(c, http.StatusForbidden, api.ErrKeyRequestDenied, "the user denied the request", nil)
	case errors.Is(err, errKeyRequestTooMany):
		return writeError(c, http.StatusTooManyRequests, api.ErrKeyRequestTooMany,
			"too many requests wait for the user's answer", nil)
	}
	return sdkOpError(c, err, nil)
}

// keyAnswer tells a tool about its key, with the state of each use it has
// asked a space for. A space the owner chose for some use serves what it was
// chosen for; any other serves the uses whose bundle it carries. Only the
// spaces the key names are looked into.
func (d *deps) keyAnswer(ctx context.Context, rec keyRecord) api.KeyMeResponse {
	out := api.KeyMeResponse{KeyInfo: rec.KeyInfo}
	if len(rec.Wanted) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, keyAnswerTimeout)
	defer cancel()
	installed := d.installedBundles(ctx, rec.Spaces)
	chosen := slices.Concat(slices.Collect(maps.Values(rec.Wanted))...)
	for _, bundle := range slices.Sorted(maps.Keys(rec.Wanted)) {
		answer := api.WantedAnswer{Bundle: bundle, State: api.WantedNotApproved, Spaces: []api.ApprovedSpace{}}
		for _, sp := range rec.Spaces {
			ids, exists := installed[sp.SpaceId]
			has := slices.Contains(ids, bundle)
			serves := has
			if slices.Contains(chosen, sp.SpaceId) {
				serves = slices.Contains(rec.Wanted[bundle], sp.SpaceId)
			}
			if exists && serves {
				answer.State = api.WantedApproved
				answer.Spaces = append(answer.Spaces, api.ApprovedSpace{KeySpace: sp, Installed: has})
			}
		}
		out.Wanted = append(out.Wanted, answer)
	}
	return out
}

// installedBundles returns the ids of the bundles in each of the spaces that
// the account still has. A space that cannot be read here has none: the tool
// installs its bundle then, which adopts the one that is there.
func (d *deps) installedBundles(ctx context.Context, spaces []api.KeySpace) map[string][]string {
	out := map[string][]string{}
	infos, err := d.sdk.Spaces().List(ctx)
	if err != nil {
		authLog.Warn("spaces of a key not listed", zap.Error(err))
	}
	for _, info := range infos {
		if info.Status != space.StatusActive || !slices.ContainsFunc(spaces, func(sp api.KeySpace) bool { return sp.SpaceId == info.Id }) {
			continue
		}
		out[info.Id] = nil
		sp, err := d.sdk.Spaces().Get(ctx, info.Id)
		if err != nil {
			continue
		}
		rows, _ := d.bundleResolver().List(ctx, sp)
		for _, row := range rows {
			out[info.Id] = append(out[info.Id], row.Id)
		}
	}
	return out
}
