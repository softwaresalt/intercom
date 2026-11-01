package pathsafe

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ContainsDotDotSegment reports whether path contains a literal ".."
// path-separator-delimited segment, checked against the original
// (uncleaned) string so a traversal component cannot be hidden by
// filepath.Clean's collapsing behavior. Both '/' and '\' are treated as
// separators regardless of GOOS, since a config file is portable text
// that may be authored on a different platform than the one that loads
// it.
//
// Export-surface limits (011.005-T, resolves 798002CB): this is a single,
// narrow lexical check, NOT a general containment control. It provides
// exactly none of the following three guarantees:
//   - No canonicalization: the input is never filepath.Clean'd,
//     filepath.Abs'd, or symlink-resolved before this check runs.
//   - No absolute-path rejection: an absolute path containing zero ".."
//     segments passes cleanly (this function only looks for the literal
//     segment; it does not reject absolute paths at all).
//   - No symlink resolution: a path that is lexically clean of ".." can
//     still, once resolved, point outside an intended root via a symlink;
//     this function cannot detect that.
//
// Callers that need real workspace containment (canonicalization,
// absolute-path rejection, AND symlink-escape detection) must use
// Root.Resolve instead, not this function alone.
func ContainsDotDotSegment(path string) bool {
	for _, part := range strings.FieldsFunc(path, func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if part == ".." {
			return true
		}
	}
	return false
}

// CLIPathKind classifies the lexical shape of a configured CLI executable
// path (copilot.cli_path). It is portable: the classification of UNC and
// device-namespace spellings does not depend on GOOS.
type CLIPathKind uint8

// CLIPathKind values.
const (
	// CLIPathEmpty is the empty string.
	CLIPathEmpty CLIPathKind = iota
	// CLIPathBare is a bare executable name resolved through PATH.
	CLIPathBare
	// CLIPathAbs is a rooted path on the current GOOS (excluding UNC/device).
	CLIPathAbs
	// CLIPathUNCOrDevice is a UNC or Windows device-namespace path.
	CLIPathUNCOrDevice
	// CLIPathDriveRelative is a Windows drive-relative path such as "C:x".
	CLIPathDriveRelative
	// CLIPathRelative is any other path containing a separator, or "." / "..".
	CLIPathRelative
)

// ClassifyCLIPath returns the CLIPathKind of path. UNC and device-namespace
// prefixes are detected before filepath.IsAbs on every GOOS.
func ClassifyCLIPath(path string) CLIPathKind {
	switch {
	case path == "":
		return CLIPathEmpty
	case hasUNCOrDevicePrefix(path):
		return CLIPathUNCOrDevice
	case filepath.IsAbs(path):
		return CLIPathAbs
	case hasWindowsDrivePrefix(path):
		return CLIPathDriveRelative
	case path == "." || path == ".." || strings.ContainsAny(path, `/\`):
		return CLIPathRelative
	default:
		return CLIPathBare
	}
}

func isSlash(b byte) bool { return b == '/' || b == '\\' }

// hasUNCOrDevicePrefix reports whether path begins with two slashes of either
// flavor (UNC, "\\.\" and "\\?\" device forms) or the NT "\??\" prefix.
func hasUNCOrDevicePrefix(path string) bool {
	if len(path) >= 2 && isSlash(path[0]) && isSlash(path[1]) {
		return true
	}
	return len(path) >= 4 && isSlash(path[0]) && path[1] == '?' && path[2] == '?' && isSlash(path[3])
}

// hasWindowsDrivePrefix reports whether path begins with an ASCII drive
// letter followed by a colon.
func hasWindowsDrivePrefix(path string) bool {
	if len(path) < 2 || path[1] != ':' {
		return false
	}
	c := path[0]
	return ('A' <= c && c <= 'Z') || ('a' <= c && c <= 'z')
}

// CLIPathErrorKind identifies a configured CLI executable's resolution failure.
type CLIPathErrorKind uint8

const (
	// CLIPathErrNone indicates successful resolution, including an empty path.
	CLIPathErrNone CLIPathErrorKind = iota
	// CLIPathErrUNCOrDevice rejects UNC and device-namespace input.
	CLIPathErrUNCOrDevice
	// CLIPathErrDriveRelative rejects Windows drive-relative input.
	CLIPathErrDriveRelative
	// CLIPathErrRelative rejects relative input containing path components.
	CLIPathErrRelative
	// CLIPathErrNotFound indicates a stat or canonicalization failure.
	CLIPathErrNotFound
	// CLIPathErrNotRegular rejects non-regular files and ADS/extra-colon paths.
	CLIPathErrNotRegular
	// CLIPathErrNotExecutable rejects Unix files without execute permissions.
	CLIPathErrNotExecutable
	// CLIPathErrBatchScript rejects .bat and .cmd input or canonical targets.
	CLIPathErrBatchScript
	// CLIPathErrLookPath indicates a PATH lookup failure.
	CLIPathErrLookPath
	// CLIPathErrAbsResolve indicates an absolute-path conversion failure.
	CLIPathErrAbsResolve
	// CLIPathErrResolvesToUNCOrDevice rejects non-local-absolute resolved paths.
	CLIPathErrResolvesToUNCOrDevice
)

// ResolveCLIPath resolves a configured CLI executable to a canonical local
// absolute regular file, or returns its refusal kind and underlying cause.
func ResolveCLIPath(p string) (string, CLIPathErrorKind, error) {
	originalExt := filepath.Ext(p)
	switch ClassifyCLIPath(p) {
	case CLIPathEmpty:
		return "", CLIPathErrNone, nil
	case CLIPathUNCOrDevice:
		return "", CLIPathErrUNCOrDevice, nil
	case CLIPathDriveRelative:
		return "", CLIPathErrDriveRelative, nil
	case CLIPathRelative:
		return "", CLIPathErrRelative, nil
	case CLIPathBare:
		found, err := exec.LookPath(p)
		if err != nil {
			return "", CLIPathErrLookPath, err
		}
		abs, err := filepath.Abs(found)
		if err != nil {
			return "", CLIPathErrAbsResolve, err
		}
		if ClassifyCLIPath(abs) != CLIPathAbs {
			return "", CLIPathErrResolvesToUNCOrDevice, nil
		}
		p = abs
	}
	if hasADSOrExtraColon(p) {
		return "", CLIPathErrNotRegular, nil
	}
	return validateResolvedCLIFile(p, originalExt)
}

// hasADSOrExtraColon permits only the colon in a Windows drive prefix.
func hasADSOrExtraColon(p string) bool {
	if hasWindowsDrivePrefix(p) {
		p = p[2:]
	}
	return strings.ContainsRune(p, ':')
}

func validateResolvedCLIFile(abs, originalExt string) (string, CLIPathErrorKind, error) {
	info, err := os.Stat(abs)
	if err != nil {
		return "", CLIPathErrNotFound, err
	}
	if !info.Mode().IsRegular() {
		return "", CLIPathErrNotRegular, nil
	}
	canonical, err := canonicalizeReparse(abs)
	if err != nil {
		return "", CLIPathErrNotFound, wrapPathError("open", abs, err)
	}
	if ClassifyCLIPath(canonical) != CLIPathAbs {
		return "", CLIPathErrResolvesToUNCOrDevice, nil
	}
	if hasADSOrExtraColon(canonical) {
		return "", CLIPathErrNotRegular, nil
	}
	cinfo, err := os.Stat(canonical)
	if err != nil {
		return "", CLIPathErrNotFound, err
	}
	if !cinfo.Mode().IsRegular() {
		return "", CLIPathErrNotRegular, nil
	}
	if strings.EqualFold(originalExt, ".bat") || strings.EqualFold(originalExt, ".cmd") ||
		isBatchScriptExt(abs) || isBatchScriptExt(canonical) {
		return "", CLIPathErrBatchScript, nil
	}
	if runtime.GOOS != "windows" && cinfo.Mode().Perm()&0o111 == 0 {
		return "", CLIPathErrNotExecutable, nil
	}
	return canonical, CLIPathErrNone, nil
}

func isBatchScriptExt(p string) bool {
	ext := filepath.Ext(p)
	return strings.EqualFold(ext, ".bat") || strings.EqualFold(ext, ".cmd")
}

// SanitizeCLIPathForMessage escapes unsafe path content for quoted diagnostics
// and leaves printable, single-quote-free paths unchanged.
func SanitizeCLIPathForMessage(p string) string {
	var b strings.Builder
	escaped := false
	for i := 0; i < len(p); {
		r, size := utf8.DecodeRuneInString(p[i:])
		invalid := r == utf8.RuneError && size == 1
		unsafeRune := invalid || !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) || r == '\''
		if unsafeRune && !escaped {
			b.Grow(len(p))
			b.WriteString(p[:i])
			escaped = true
		}
		if escaped {
			switch {
			case invalid:
				quoted := strconv.QuoteToASCII(p[i : i+size])
				b.WriteString(quoted[1 : len(quoted)-1])
			case r == '\'':
				b.WriteString(`\x27`)
			case unsafeRune:
				quoted := strconv.QuoteRuneToASCII(r)
				b.WriteString(quoted[1 : len(quoted)-1])
			default:
				b.WriteString(p[i : i+size])
			}
		}
		i += size
	}
	if !escaped {
		return p
	}
	return b.String()
}
