package models

import (
	"sort"

	"github.com/akashc777/OneCamp/helpers"
)

// DisplayName is the name people see for this member, by the one rule
// (helpers.PersonDisplayName): display name, else full name, else the
// address's part before the @. "" for a nil user.
func (u *DgraphUser) DisplayName() string {
	if u == nil {
		return ""
	}
	return helpers.PersonDisplayName(u.UserName, u.UserFullName, u.EmailID)
}

// Public is what anyone may be shown of a member, as an inbox item or a feed
// shows them: their id, names, picture and whether they're a bot. Never their
// email, nor anything else the graph holds of them. nil for a nil user, or one
// with no id.
func (u *DgraphUser) Public() *DgraphUser {
	if u == nil || u.Uuid == "" {
		return nil
	}
	return &DgraphUser{Uuid: u.Uuid, UserName: u.UserName, UserFullName: u.UserFullName, ProfileKey: u.ProfileKey, IsBot: u.IsBot}
}

// SortUsersByName orders people by user_name as Dgraph's orderasc does (byte
// by byte, anyone without one last), then by uuid. Member lists are sorted
// here rather than in the query: Dgraph stops a sorted block at 1,000
// without saying so, and a workspace can be bigger than that.
func SortUsersByName(users []*DgraphUser) {
	sort.SliceStable(users, func(i, j int) bool {
		a, b := users[i], users[j]
		switch {
		case a == nil || b == nil:
			return a != nil && b == nil
		case (a.UserName == "") != (b.UserName == ""):
			return b.UserName == ""
		case a.UserName != b.UserName:
			return a.UserName < b.UserName
		}
		return a.Uuid < b.Uuid
	})
}

// MarkAdmins marks each of members who is among admins (by uuid) an admin.
// Pure. A set, not a walk of two sorted lists side by side: a list filtered
// on its own (a deactivated admin, an external member) can't put the walk
// out of step.
func MarkAdmins(members, admins []*DgraphUser) {
	if len(admins) == 0 {
		return
	}
	isAdmin := make(map[string]bool, len(admins))
	for _, a := range admins {
		if a != nil && a.Uuid != "" {
			isAdmin[a.Uuid] = true
		}
	}
	for _, m := range members {
		if m != nil && isAdmin[m.Uuid] {
			m.IsAdmin = true
		}
	}
}
