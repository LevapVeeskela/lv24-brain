package domain

import "slices"

// Capability is one server-side power a global role may hold. The table in
// roleCapabilities is the single source of truth for S4 §4; the HTTP layer
// asks Role.Can instead of comparing role names.
type Capability string

const (
	// CapReadShared reads project- and org-visible records where the project
	// ACL allows.
	CapReadShared Capability = "records.read_shared"
	// CapReadOwnPrivate reads the caller's own private records and sessions.
	CapReadOwnPrivate Capability = "records.read_own_private"
	// CapWrite writes records, own sessions and own takeaways.
	CapWrite Capability = "records.write"
	// CapShareOwn shares an own private record to a project.
	CapShareOwn Capability = "records.share_own"
	// CapReadOthersPrivate reads other users' private records and sessions
	// (always audited).
	CapReadOthersPrivate Capability = "records.read_others_private"
	// CapManageUsers manages viewer and member accounts and revokes their
	// sessions, machines and tokens.
	CapManageUsers Capability = "users.manage"
	// CapManageProjects manages projects and project ACLs, and moderates any
	// record inside a project (edit or delete records of other authors).
	CapManageProjects Capability = "projects.manage"
	// CapConnectors runs server-side connectors (an existing admin route not
	// listed in §4; kept at admin level).
	CapConnectors Capability = "connectors.run"
	// CapReadAudit reads the audit log and server logs.
	CapReadAudit Capability = "audit.read"
	// CapManageAdmins creates, changes or removes an admin or superadmin
	// account, including its sessions and tokens.
	CapManageAdmins Capability = "admins.manage"
	// CapManageSettings changes server settings and the capture policy.
	CapManageSettings Capability = "settings.manage"
	// CapReadSettings reads the server settings (S4 §7: admins read,
	// superadmins change).
	CapReadSettings Capability = "settings.read"
	// CapRunDatasetJobs runs dataset jobs (S6).
	CapRunDatasetJobs Capability = "datasets.run"
	// CapDeleteUserData deletes a user's data and sets legal holds.
	CapDeleteUserData Capability = "userdata.delete"
	// CapReadOwnMachines lists the caller's own enrolled machines (S4 §6.1).
	// Every role holds it: a viewer may sign in from a machine too.
	CapReadOwnMachines Capability = "machines.read_own"
	// CapManageOwnMachines enrols, renames and revokes the caller's own
	// machines. It changes only the caller's credentials, so every role holds
	// it, but a token needs the write scope: a read-only token cannot mint or
	// revoke machine tokens.
	CapManageOwnMachines Capability = "machines.manage_own"
	// CapExportOwn exports the caller's own records as an LvEF archive
	// (POST /v1/export?scope=me, S4 §10).
	CapExportOwn Capability = "exchange.export_own"
	// CapExportAll exports an organisation-wide or another user's archive
	// (scope=org, scope=user:<id>); private records of others are audited.
	CapExportAll Capability = "exchange.export"
	// CapImport imports an LvEF archive as the caller (POST /v1/import).
	CapImport Capability = "exchange.import"
	// CapDatasetOwn runs dataset jobs over the caller's own data
	// (POST /v1/datasets with scope=me, S6 §8) and sets the caller's dataset
	// consent. Organisation jobs need CapRunDatasetJobs.
	CapDatasetOwn Capability = "datasets.own"
)

// allCapabilities lists every capability in table order.
var allCapabilities = []Capability{
	CapReadShared, CapReadOwnPrivate, CapWrite, CapShareOwn,
	CapReadOthersPrivate, CapManageUsers, CapManageProjects, CapConnectors,
	CapReadAudit, CapManageAdmins, CapManageSettings, CapRunDatasetJobs,
	CapDeleteUserData, CapReadOwnMachines, CapManageOwnMachines, CapReadSettings,
	CapExportOwn, CapExportAll, CapImport,
	CapDatasetOwn,
}

// capabilityScope is the API token scope a capability needs: a scoped token
// narrows its owner's capabilities to those its scopes cover.
var capabilityScope = map[Capability]TokenScope{
	CapReadShared:        TokenScopeRead,
	CapReadOwnPrivate:    TokenScopeRead,
	CapWrite:             TokenScopeWrite,
	CapShareOwn:          TokenScopeWrite,
	CapReadOthersPrivate: TokenScopeAdmin,
	CapManageUsers:       TokenScopeAdmin,
	CapManageProjects:    TokenScopeAdmin,
	CapConnectors:        TokenScopeAdmin,
	CapReadAudit:         TokenScopeAdmin,
	CapManageAdmins:      TokenScopeSuperadmin,
	CapManageSettings:    TokenScopeSuperadmin,
	CapRunDatasetJobs:    TokenScopeSuperadmin,
	CapDeleteUserData:    TokenScopeSuperadmin,
	CapReadOwnMachines:   TokenScopeRead,
	CapManageOwnMachines: TokenScopeWrite,
	CapReadSettings:      TokenScopeAdmin,
	CapExportOwn:         TokenScopeRead,
	CapExportAll:         TokenScopeSuperadmin,
	CapImport:            TokenScopeSuperadmin,
	CapDatasetOwn:        TokenScopeRead,
}

// roleCapabilities is the S4 §4 table. A viewer writes nothing and has no
// private space (Q-S4-3); admins hold every user-facing power except the
// superadmin row group.
var roleCapabilities = map[Role][]Capability{
	RoleViewer: {CapReadShared, CapReadOwnMachines, CapManageOwnMachines},
	RoleMember: {
		CapReadShared, CapReadOwnPrivate, CapWrite, CapShareOwn,
		CapReadOwnMachines, CapManageOwnMachines,
		CapExportOwn,
		CapDatasetOwn,
	},
	RoleAdmin: {
		CapReadShared, CapReadOwnPrivate, CapWrite, CapShareOwn,
		CapReadOthersPrivate, CapManageUsers, CapManageProjects, CapConnectors,
		CapReadAudit, CapReadOwnMachines, CapManageOwnMachines, CapReadSettings,
		CapExportOwn,
		CapDatasetOwn,
	},
	RoleSuperadmin: slices.Clone(allCapabilities),
}

// AllCapabilities returns every capability in table order.
func AllCapabilities() []Capability { return slices.Clone(allCapabilities) }

// Valid reports whether c is a known capability.
func (c Capability) Valid() bool {
	_, ok := capabilityScope[c]
	return ok
}

// Scope is the API token scope c needs. An unknown capability needs the
// superadmin scope, the narrowest grant.
func (c Capability) Scope() TokenScope {
	if scope, ok := capabilityScope[c]; ok {
		return scope
	}
	return TokenScopeSuperadmin
}

// Can reports whether role r holds capability c. Unknown roles hold nothing.
func (r Role) Can(c Capability) bool {
	return slices.Contains(roleCapabilities[r], c)
}

// Capabilities returns the capabilities of r in table order.
func (r Role) Capabilities() []Capability {
	return slices.Clone(roleCapabilities[r])
}

// MinRoleFor is the least privileged role holding c, or "" when none does.
func MinRoleFor(c Capability) Role {
	for _, role := range []Role{RoleViewer, RoleMember, RoleAdmin, RoleSuperadmin} {
		if role.Can(c) {
			return role
		}
	}
	return ""
}

// AccountCapability is what an actor needs to create, change, remove or
// revoke credentials of an account holding role target: admins and
// superadmins are managed only by superadmins.
func AccountCapability(target Role) Capability {
	if target.Privileged() {
		return CapManageAdmins
	}
	return CapManageUsers
}
