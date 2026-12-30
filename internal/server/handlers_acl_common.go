package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/labstack/echo/v4"

	"github.com/anyproto/any-sync-sdk/space"
	anynet "github.com/anyproto/any-sync/net"

	"github.com/anyproto/any/internal/api"
)

// parsePermission turns a wire permission string into the SDK enum.
// Returns ok=false on unknown values so callers can emit a precise
// 400 invalid_request rather than a fall-through 500.
func parsePermission(s string) (space.Permission, bool) {
	switch s {
	case api.SpacePermissionNone, "":
		return space.PermissionNone, true
	case api.SpacePermissionReader:
		return space.PermissionReader, true
	case api.SpacePermissionGuest:
		return space.PermissionGuest, true
	case api.SpacePermissionWriter:
		return space.PermissionWriter, true
	case api.SpacePermissionAdmin:
		return space.PermissionAdmin, true
	case api.SpacePermissionOwner:
		return space.PermissionOwner, true
	default:
		return space.PermissionNone, false
	}
}

// parseOldOwnerPerm reads the role the previous owner keeps after an
// ownership change: reader, writer or admin. done reports that it wrote
// the 400 for any other value.
func parseOldOwnerPerm(c echo.Context, raw string) (perm space.Permission, resp error, done bool) {
	if raw == "" {
		return perm, writeError(c, http.StatusBadRequest, "request.missing_field", "oldOwnerPerm required", nil), true
	}
	perm, ok := parsePermission(raw)
	if !ok {
		return perm, writeError(c, http.StatusBadRequest, "request.schema",
			"unknown permission", map[string]any{"got": raw}), true
	}
	switch perm {
	case space.PermissionReader, space.PermissionWriter, space.PermissionAdmin:
		return perm, nil, false
	}
	return perm, writeError(c, http.StatusBadRequest, "request.invalid_field",
		"oldOwnerPerm is reader, writer or admin", map[string]any{"field": "oldOwnerPerm", "got": raw}), true
}

// duplicateIdentityError answers a list that names an identity twice;
// field is the request field that carries the list. done is false for
// a list of distinct identities.
func duplicateIdentityError(c echo.Context, identities []string, field string) (resp error, done bool) {
	seen := make(map[string]struct{}, len(identities))
	for _, id := range identities {
		if _, twice := seen[id]; twice {
			return repeatedIdentityError(c, field), true
		}
		seen[id] = struct{}{}
	}
	return nil, false
}

// repeatedIdentityError is the 400 of a list that names an identity
// twice; field is the request field that carries the list.
func repeatedIdentityError(c echo.Context, field string) error {
	return writeError(c, http.StatusBadRequest, "request.invalid_field",
		"an identity is listed more than once", map[string]any{"field": field})
}

// memberStatusString mirrors the SDK enum onto the wire constants.
func memberStatusString(s space.MemberStatus) string {
	switch s {
	case space.MemberStatusJoining:
		return api.MemberStatusJoining
	case space.MemberStatusActive:
		return api.MemberStatusActive
	case space.MemberStatusRemoved:
		return api.MemberStatusRemoved
	case space.MemberStatusDeclined:
		return api.MemberStatusDeclined
	case space.MemberStatusRemoving:
		return api.MemberStatusRemoving
	case space.MemberStatusCanceled:
		return api.MemberStatusCanceled
	default:
		return api.MemberStatusUnknown
	}
}

// memberToAPI shapes one space.Member onto the wire.
func memberToAPI(m space.Member) api.Member {
	return api.Member{
		Identity:        m.Identity,
		Permission:      spacePermissionString(m.Permission),
		Status:          memberStatusString(m.Status),
		Name:            m.Name,
		Description:     m.Description,
		IconCID:         m.IconCID,
		RequestRecordId: m.RequestRecordId,
	}
}

// aclOpError maps ACL-side errors onto the canonical envelope. The
// SDK doesn't yet expose typed sentinels for most of these — substring
// matches are the pragmatic route until it does. Conservative: known
// patterns get specific 4xx codes, everything else falls through to
// sdkOpError (500 internal).
func aclOpError(c echo.Context, err error, details map[string]any) error {
	if err == nil {
		return nil
	}
	if networkUnreachable(c, err) {
		return writeNetworkUnreachable(c, err, details)
	}
	if requestCancelled(c, err) {
		return writeError(c, http.StatusServiceUnavailable, "server.unavailable", "request cancelled", nil)
	}
	if errors.Is(err, space.ErrPlanRequired) {
		return planRequiredError(c, details)
	}
	if errors.Is(err, space.ErrNotFound) {
		return writeError(c, http.StatusNotFound, "members.not_found", err.Error(), details)
	}
	if errors.Is(err, space.ErrAccountNotFound) {
		return writeError(c, http.StatusNotFound, "members.not_found",
			"the space's ACL holds no account of this identity", details)
	}
	if errors.Is(err, space.ErrAclRecordNotFound) {
		return writeError(c, http.StatusNotFound, "acl.record_not_found",
			"the space's ACL holds no such record", details)
	}
	if errors.Is(err, space.ErrInviteNotFound) {
		return writeError(c, http.StatusNotFound, "invite.not_found",
			"the space's ACL holds no such invite", details)
	}
	// Before the text matches below: the parent's refusal is worded
	// "permission denied" too.
	if resp, done := childSpaceError(c, err, details); done {
		return resp
	}
	// The coordinator's own refusal: the owner's invite create, guest
	// key and direct add first make the space shareable, and it holds
	// another account as the owner.
	if errors.Is(err, space.ErrCoordinatorForbidden) {
		return writeError(c, http.StatusForbidden, "acl.forbidden",
			"the coordinator refuses this operation for this account", details)
	}
	// The coordinator refuses ACL records for a space it holds as
	// deleted or in pending deletion, which an account deletion makes
	// of every space the account owns.
	if errors.Is(err, space.ErrCoordinatorSpaceDeleted) {
		return writeError(c, http.StatusConflict, "acl.space_deleted",
			"the network refuses ACL changes for this space: it is deleted there, or its owner's account deletion is pending", details)
	}
	// Before sdkOpError, which reads the same sentinel on a content
	// write as space.read_only.
	if errors.Is(err, space.ErrInsufficientPermissions) {
		return writeError(c, http.StatusForbidden, "acl.forbidden",
			"the space's ACL refuses this operation for this account's role", details)
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "no permissions") || strings.Contains(msg, "permission denied"):
		return writeError(c, http.StatusForbidden, "acl.forbidden", msg, details)
	// STOPGAP: matched on message text until the SDK types the network's
	// refusal of an ACL record, which arrives as text only: the
	// documented 403 of the /v1/children ACL routes on a top-level space
	// of another account.
	case strings.Contains(msg, "insufficient permissions"):
		return writeError(c, http.StatusForbidden, "acl.forbidden", msg, details)
	}
	return sdkOpError(c, err, details)
}

// aclIdentityOpError is aclOpError for an op that takes account
// identities in field: a malformed one is the caller's 400, and so is
// an account named twice. The message is static: the SDK error quotes
// the raw input.
func aclIdentityOpError(c echo.Context, err error, field string, details map[string]any) error {
	if errors.Is(err, space.ErrBadIdentity) {
		return writeError(c, http.StatusBadRequest, "request.invalid_field",
			"invalid account identity", map[string]any{"field": field})
	}
	// A direct add carries this sentinel under ErrAlreadyMember too:
	// shareOpError answers that one first.
	if errors.Is(err, space.ErrDuplicateAccounts) {
		return repeatedIdentityError(c, field)
	}
	return aclOpError(c, err, details)
}

// shareTimeout bounds the wait for the space's first push on a route
// that shares a space (invite create, guest key, direct add): the SDK
// ends that wait with the caller's context, and nothing after it. Its
// own wait, 35 s, outlasts the 30 s request timeout of the CLI and of
// the Go client.
var shareTimeout = 20 * time.Second

// firstPushRetryAfter is the Retry-After, in seconds, of 409
// space.not_pushed on those routes: the period of the SDK's head sync,
// whose every round pushes a space no node holds.
const firstPushRetryAfter = "30"

// shareContext is the context of an SDK call that shares a space.
func shareContext(c echo.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.Request().Context(), shareTimeout)
}

// shareOpError maps the errors of the calls that share a space: invite
// create, guest key and direct add, which need the space on the
// network. field is the request field that carries identities, "" for
// a call that takes none.
func shareOpError(c echo.Context, err error, field string, details map[string]any) error {
	// The wait for the space's first push ran out: the SDK's own, or the
	// call's time during it.
	if errors.Is(err, space.ErrSpaceUnknown) {
		c.Response().Header().Set(echo.HeaderRetryAfter, firstPushRetryAfter)
		return spaceNotPushedError(c, details)
	}
	// No coordinator or node could be reached.
	if errors.Is(err, anynet.ErrUnableToConnect) {
		return writeError(c, http.StatusServiceUnavailable, "network.unreachable",
			"the network could not be reached", details)
	}
	// A direct add that names a member: the whole batch is refused.
	if errors.Is(err, space.ErrAlreadyMember) {
		return writeError(c, http.StatusConflict, "acl.already_member",
			"an account of the batch is a member of the space already: nobody of the batch is added", details)
	}
	if field != "" {
		return aclIdentityOpError(c, err, field, details)
	}
	return aclOpError(c, err, details)
}

// shareError maps the error of a call that shares sp. On a child whose
// row holds the refusal space_limit_reached, the sentinel of the plan
// limits is that refusal: the creator's own limit of spaces.
func shareError(c echo.Context, sp space.Space, err error, field string) error {
	details := map[string]any{"spaceId": sp.Id()}
	if errors.Is(err, space.ErrCoordinatorLimitReached) && sp.Info().Refusal == space.RefusalSpaceLimitReached {
		return spacesLimitError(c, details)
	}
	return shareOpError(c, err, field, details)
}

// spaceNotPushedError answers for a space of the account's own that the
// coordinator does not know yet.
func spaceNotPushedError(c echo.Context, details map[string]any) error {
	return writeError(c, http.StatusConflict, "space.not_pushed",
		"the space has not reached the network yet; retry once its first push has landed", details)
}

// resolveShareSpace is resolveSpace for invite create, direct add and
// the guest key routes: a space that does not open answers by its row
// (unopenedSpaceError).
func (d *deps) resolveShareSpace(c echo.Context) (space.Space, error, bool) {
	ctx, id := c.Request().Context(), c.Param("spaceId")
	if id == "" {
		return d.resolveSpace(c)
	}
	sp, err := d.sdk.Spaces().Get(ctx, id)
	if err == nil {
		return sp, nil, false
	}
	var row space.SpaceInfo
	if errors.Is(err, space.ErrSpaceNotAvailable) {
		row, _ = d.activeSpace(ctx, id)
	}
	return nil, unopenedSpaceError(c, err, id, row), true
}

// unopenedSpaceError maps the error of a space that did not open, row
// being the account's row of it. A refused child is on no node, so a
// device that does not store it cannot open it: the answer is the code
// of the refusal on its row.
func unopenedSpaceError(c echo.Context, err error, spaceId string, row space.SpaceInfo) error {
	if errors.Is(err, space.ErrSpaceNotAvailable) && row.Status == space.StatusActive && row.Refusal != space.RefusalNone {
		return unpushedSpaceError(c, row)
	}
	return spaceError(c, err, spaceId)
}

// derivedUnshareable refuses to share a derived space. Such a space
// belongs to one account for good: the network admits no second
// member, and words that refusal as a plan limit.
func (d *deps) derivedUnshareable(c echo.Context, sp space.Space) (error, bool) {
	if !sp.Info().Derived && !d.isDerivedSpaceId(sp.Id()) {
		return nil, false
	}
	return writeError(c, http.StatusConflict, "space.derived_unshareable",
		"a derived space belongs to its account alone and cannot be shared",
		map[string]any{"spaceId": sp.Id()}), true
}

// inviteDecodeError reshapes an invalid-invite failure into a uniform
// 400 invite.invalid envelope. The message is static so it never leaks
// SDK internal types or paths.
func inviteDecodeError(c echo.Context) error {
	return writeError(c, http.StatusBadRequest, "invite.invalid",
		"invite token is malformed or not recognized", nil)
}
