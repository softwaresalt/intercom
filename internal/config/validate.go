package config

import (
	"errors"
	"fmt"

	"github.com/softwaresalt/intercom-go/internal/apperr"
	"github.com/softwaresalt/intercom-go/internal/pathsafe"
)

// Validate performs one unconditional, fail-fast validation pass over c,
// returning on the first violated rule. Rule order is fixed so a given
// invalid config always yields the same error (requirement R8): rules 1-7,
// then the [remote] group, then the [timeouts].approval_seconds bound.
//
// Canonicalized paths (the default workspace root, and each non-empty
// [[workspace]].path) are computed into locals and committed to the
// receiver only after every rule has passed, so a failed validation never
// mutates its receiver (Decision R10, Protected Invariant I6).
func (c *Config) Validate() (Report, error) {
	var report Report

	// Rule 1: max_concurrent_sessions must be non-zero (config.rs:540).
	if c.MaxConcurrentSessions == 0 {
		return report, apperr.New(apperr.KindConfig, "max_concurrent_sessions must be greater than zero")
	}

	// Rule 2a: default_workspace_root must be set. Required so an absent
	// or explicitly-empty root never reaches pathsafe.NewRoot(""), where
	// filepath.Abs("") resolves to the process working directory and
	// EvalSymlinks succeeds — silently binding the workspace root to the
	// CWD. This is a Go-specific hazard with no oracle analogue (Rust's
	// canonicalize("") returns ENOENT).
	if c.DefaultWorkspaceRoot == "" {
		return report, apperr.New(apperr.KindConfig, "default_workspace_root must be set")
	}

	// Rule 2b: default_workspace_root must canonicalize (config.rs:543-547).
	root, err := pathsafe.NewRoot(c.DefaultWorkspaceRoot)
	if err != nil {
		return report, apperr.Newf(apperr.KindConfig, "default_workspace_root invalid: %s", pathErrorMessage(err))
	}

	// Rules 3-4: per-entry workspace_id presence and uniqueness checks.
	if err := validateMappingFields(c.Workspaces); err != nil {
		return report, err
	}

	// Rule 5: the [copilot] section must be well-formed: cli_path (§6.2) and
	// startup_timeout_seconds share this one rule slot so the validation
	// contract stays at exactly 7 rules.
	resolvedCLIPath, err := validateCLIPath(c.Copilot.CLIPath, &report)
	if err != nil {
		return report, err
	}
	if c.Copilot.StartupTimeoutSeconds == 0 {
		return report, apperr.New(apperr.KindConfig, "copilot.startup_timeout_seconds must be greater than zero")
	}
	if c.Copilot.StartupTimeoutSeconds > MaxCopilotStartupTimeoutSeconds {
		return report, apperr.Newf(apperr.KindConfig, "copilot.startup_timeout_seconds must not exceed %d", MaxCopilotStartupTimeoutSeconds)
	}

	// Rule 6: each non-empty [[workspace]].path must canonicalize
	// (divergence V7 — the oracle passes this straight into a subprocess
	// current_dir() unvalidated; P2 treats each mapping path as an
	// explicitly authorized workspace root, closing a containment gap a
	// later phase would otherwise inherit).
	canonicalWorkspacePaths := make([]string, len(c.Workspaces))
	for i, m := range c.Workspaces {
		if m.Path == "" {
			continue
		}
		wsRoot, err := pathsafe.NewRoot(m.Path)
		if err != nil {
			return report, apperr.Newf(apperr.KindConfig, "workspace path invalid for workspace_id '%s': %s", m.WorkspaceID, pathErrorMessage(err))
		}
		canonicalWorkspacePaths[i] = wsRoot.Path()
	}

	// Rule 7: database.path must not contain a '..' segment (divergence
	// V8 — the oracle leaves it unrestricted while a later phase creates
	// parent directories there, an arbitrary-write primitive otherwise).
	// Absolute paths remain permitted as an explicit, visible operator
	// privilege.
	//
	// CONSTITUTION CHECK EXCEPTION (011.003-T, resolves 8D953C4B) — dated
	// 2026-09-06, bounded and expiring:
	//
	//   Principle: III. Workspace Isolation.
	//   Divergence: database.path is validated with the lighter
	//     ContainsDotDotSegment lexical check above, NOT routed through
	//     pathsafe.NewRoot/Root.Resolve (the containment control every
	//     other path-shaped config field in this file uses).
	//   Rejected simpler alternative (branch (a)): route database.path
	//     through pathsafe.NewRoot/Resolve like DefaultWorkspaceRoot and
	//     each [[workspace]].path above. Found INFEASIBLE:
	//     pathsafe.normalize rejects every absolute candidate outright,
	//     and NewRoot additionally requires an ALREADY-EXISTING directory
	//     — but database.path names a not-yet-existing FILE, and rule 7's
	//     own contract deliberately permits an absolute path here as a
	//     visible operator privilege (unlike the workspace-relative-only
	//     fields). Forcing branch (a) would reject every legitimate
	//     absolute database.path and require a new pathsafe capability
	//     for a not-yet-existing-file root, which is out of scope here.
	//   Why Principle III is NOT breached today: measured directly — no
	//     code in this module or elsewhere in internal/** or cmd/** opens,
	//     writes, or creates database.path (confirmed mechanically by
	//     scripts/check-write-path-precondition.sh, 011.004-T). The
	//     divergence above is therefore LATENT, not live.
	//   Bound / expiry trigger: this exception expires — and containment
	//     must be added to database.path BEFORE it does — at the exact
	//     same trigger as scripts/check-write-path-precondition.sh's own
	//     gate: the first code path that actually opens, creates, or
	//     writes database.path. (070.001-T: the first production
	//     pathsafe.Root.Resolve caller, process workspace resolution in
	//     internal/app, is a read-only use and does not touch database.path,
	//     so it does not trip this trigger; see the register addendum in
	//     internal/pathsafe's package doc.) The consolidated risk register in
	//     internal/pathsafe's package doc (root.go) names the same
	//     trigger for its own tracked findings, so all three artifacts
	//     (this exception, the register, and the mechanical gate) expire
	//     together.
	if pathsafe.ContainsDotDotSegment(c.Database.Path) {
		return report, apperr.New(apperr.KindConfig, "database.path must not contain '..' segments")
	}

	// Remote rule group (MVP; ADR MVP-2/MVP-3): a separate group that runs
	// after the seven shipped rules, so their fixed order is untouched.
	if err := validateRemote(c.Remote); err != nil {
		return report, err
	}

	// Timeouts rule: [timeouts].approval_seconds is bounded above (zero stays
	// valid). Runs after [remote] and before the deferred commit below so a
	// failure never mutates the receiver.
	if c.Timeouts.ApprovalSeconds > MaxApprovalTimeoutSeconds {
		return report, apperr.Newf(apperr.KindConfig, "timeouts.approval_seconds must not exceed %d", MaxApprovalTimeoutSeconds)
	}

	// Deferred commit: every rule has passed.
	c.DefaultWorkspaceRoot = root.Path()
	c.Copilot.CLIPath = resolvedCLIPath
	for i, p := range canonicalWorkspacePaths {
		if p != "" {
			c.Workspaces[i].Path = p
		}
	}

	return report, nil
}

// pathErrorMessage extracts the underlying message from a
// pathsafe.NewRoot error, avoiding the redundant nested phrasing that
// would result from embedding the full apperr.Error.Error() rendering
// (which already carries its own "path violation: " kind prefix) inside
// this package's own "{field} invalid: {message}" wrapper. Falls back to
// err.Error() if err is not an *apperr.Error (defensive; pathsafe.NewRoot
// always returns one today).
func pathErrorMessage(err error) string {
	var appErr *apperr.Error
	if errors.As(err, &appErr) {
		return appErr.Message()
	}
	return err.Error()
}

// validateCLIPath implements validation rule 5 using the shared
// pathsafe.ResolveCLIPath resolver and returns the value to commit to
// Copilot.CLIPath once every rule has passed. Empty is valid. UNC and
// device-namespace, drive-relative, and other relative paths are rejected.
// Non-empty paths must resolve to canonical local regular executables, not
// batch scripts or ADS paths. A bare name is resolved via PATH; if it cannot be
// resolved a single non-fatal advisory is appended to report.Warnings and
// the name is returned unchanged.
func validateCLIPath(cliPath string, report *Report) (string, error) {
	// Config diagnostics intentionally omit the cause to preserve their
	// message contract; the adapter retains it at the spawn-time gate.
	resolved, errKind, _ := pathsafe.ResolveCLIPath(cliPath)
	safe := pathsafe.SanitizeCLIPathForMessage(cliPath)
	switch errKind {
	case pathsafe.CLIPathErrNone:
		return resolved, nil
	case pathsafe.CLIPathErrLookPath:
		report.Warnings = append(report.Warnings, fmt.Sprintf("copilot.cli_path '%s' was not resolvable via PATH", safe))
		return cliPath, nil
	case pathsafe.CLIPathErrUNCOrDevice:
		return "", apperr.Newf(apperr.KindConfig, "copilot.cli_path '%s' must not be a UNC or device-namespace path; use an absolute path, a bare name, or empty", safe)
	case pathsafe.CLIPathErrDriveRelative:
		return "", apperr.Newf(apperr.KindConfig, "copilot.cli_path '%s' must not be drive-relative; use an absolute path, a bare name, or empty", safe)
	case pathsafe.CLIPathErrRelative:
		return "", apperr.Newf(apperr.KindConfig, "copilot.cli_path '%s' must not be relative; use an absolute path, a bare name, or empty", safe)
	case pathsafe.CLIPathErrNotFound:
		return "", apperr.Newf(apperr.KindConfig, "copilot.cli_path '%s' does not exist", safe)
	case pathsafe.CLIPathErrNotRegular:
		return "", apperr.Newf(apperr.KindConfig, "copilot.cli_path '%s' must be a regular file", safe)
	case pathsafe.CLIPathErrNotExecutable:
		return "", apperr.Newf(apperr.KindConfig, "copilot.cli_path '%s' must be executable", safe)
	case pathsafe.CLIPathErrBatchScript:
		return "", apperr.Newf(apperr.KindConfig, "copilot.cli_path '%s' must not be a .bat or .cmd batch script", safe)
	case pathsafe.CLIPathErrAbsResolve:
		return "", apperr.Newf(apperr.KindConfig, "copilot.cli_path '%s' could not be resolved to an absolute path", safe)
	case pathsafe.CLIPathErrResolvesToUNCOrDevice:
		return "", apperr.Newf(apperr.KindConfig, "copilot.cli_path '%s' must not resolve to a UNC or device-namespace path", safe)
	default:
		return "", apperr.Newf(apperr.KindConfig, "copilot.cli_path '%s' resolution failed with unknown error kind %d", safe, errKind)
	}
}

// validateMappingFields implements validation rules 3-4: each
// [[workspace]] entry must declare a non-empty workspace_id (rule 3), and
// workspace_id must be unique across entries (rule 4).
//
// Entries are checked in declaration order; the first offending entry
// wins, and within one entry rule 3 is checked before rule 4.
func validateMappingFields(mappings []WorkspaceMapping) error {
	seenWorkspaceIDs := make(map[string]struct{}, len(mappings))
	for _, m := range mappings {
		if m.WorkspaceID == "" {
			return apperr.New(apperr.KindConfig, "workspace_id cannot be empty in [[workspace]] entry")
		}
		if _, dup := seenWorkspaceIDs[m.WorkspaceID]; dup {
			return apperr.Newf(apperr.KindConfig, "duplicate workspace_id '%s' in [[workspace]] entries", m.WorkspaceID)
		}
		seenWorkspaceIDs[m.WorkspaceID] = struct{}{}
	}
	return nil
}
