package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/anyproto/any-sync-sdk/space"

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
	// The coordinator's own refusal: make-shareable, the precondition
	// of invite create and direct add, is owner-only.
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
	case strings.Contains(msg, "insufficient permissions"):
		// STOPGAP: a node's refusal of an ACL record arrives as text.
		return writeError(c, http.StatusForbidden, "acl.forbidden", msg, details)
	}
	return sdkOpError(c, err, details)
}

// aclIdentityOpError is aclOpError for an op that takes account
// identities in field: a malformed one is the caller's 400. The message
// is static: the SDK error quotes the raw input.
func aclIdentityOpError(c echo.Context, err error, field string, details map[string]any) error {
	if errors.Is(err, space.ErrBadIdentity) {
		return writeError(c, http.StatusBadRequest, "request.invalid_field",
			"invalid account identity", map[string]any{"field": field})
	}
	return aclOpError(c, err, details)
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
