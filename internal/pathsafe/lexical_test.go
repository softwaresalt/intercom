package pathsafe

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// TestNormalizeRejectsTraversal verifies escape attempts are rejected with
// "path attempts to escape workspace".
func TestNormalizeRejectsTraversal(t *testing.T) {
	cases := []string{
		"../secret.txt",
		"src/../../secret.txt",
		"subdir/../../escape.txt",
	}
	for _, c := range cases {
		_, err := normalize(c)
		if err == nil {
			t.Fatalf("normalize(%q) = nil error, want error containing %q", c, escapeMsg)
		}
		if !strings.Contains(err.Error(), escapeMsg) {
			t.Fatalf("normalize(%q) error = %q, want to contain %q", c, err.Error(), escapeMsg)
		}
	}
}

// TestNormalizeRejectsAbsoluteAndVolumeRelative verifies absolute and
// volume-relative candidates are rejected with the absolute-path message,
// including the Windows drive-relative form (finding SEC-1, SEC-2).
func TestNormalizeRejectsAbsoluteAndVolumeRelative(t *testing.T) {
	cases := []string{"/etc/passwd"}
	if runtime.GOOS == "windows" {
		cases = append(cases, `C:\Windows\system32`, "C:foo")
	}

	for _, c := range cases {
		_, err := normalize(c)
		if err == nil {
			t.Fatalf("normalize(%q) = nil error, want error containing %q", c, absMsg)
		}
		if !strings.Contains(err.Error(), absMsg) {
			t.Fatalf("normalize(%q) error = %q, want to contain %q", c, err.Error(), absMsg)
		}
	}
}

// TestNormalizeDoesNotOverRejectLiteralBackslashOnNonWindows verifies that a
// relative candidate merely beginning with a literal backslash byte is not
// rejected as "rooted" on non-Windows platforms, where '\' has no
// path-separator meaning. This guards the isRooted GOOS-gating fix: only the
// leading-'/' check applies unconditionally; the leading-'\' check is scoped
// to runtime.GOOS == "windows".
func TestNormalizeDoesNotOverRejectLiteralBackslashOnNonWindows(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("backslash is a path separator on windows; this case is windows-drive-relative there, not a literal filename byte")
	}

	components, err := normalize(`\odd-filename.txt`)
	if err != nil {
		t.Fatalf(`normalize("\odd-filename.txt") returned unexpected error: %v`, err)
	}
	if len(components) != 1 || components[0] != `\odd-filename.txt` {
		t.Fatalf(`normalize("\odd-filename.txt") = %v, want a single literal component`, components)
	}
}

// TestNormalizePreservesSafeInteriorTraversal verifies a/b/../c.txt
// normalizes to a/c.txt and ./src/main.go normalizes to src/main.go
// (finding GO-13, proving Clean equivalence).
func TestNormalizePreservesSafeInteriorTraversal(t *testing.T) {
	cases := map[string]string{
		"a/b/../c.txt":  filepath.Join("a", "c.txt"),
		"./src/main.go": filepath.Join("src", "main.go"),
	}
	for input, want := range cases {
		components, err := normalize(input)
		if err != nil {
			t.Fatalf("normalize(%q) returned unexpected error: %v", input, err)
		}
		got := filepath.Join(components...)
		if got != want {
			t.Fatalf("normalize(%q) joined = %q, want %q", input, got, want)
		}
	}
}

// TestNormalizeTreatsUnexpandedEnvVarSegmentLiterally pins 011.008-T
// (resolves 8472E0A1 item (g)): a candidate segment shaped like an
// unexpanded environment-variable reference ("$VAR" or "%VAR%") is treated
// as an ordinary, literal path component -- never substituted with an
// environment value. This proves normalize performs no expansion of any
// kind; expansion (if wanted) is entirely the caller's responsibility.
func TestNormalizeTreatsUnexpandedEnvVarSegmentLiterally(t *testing.T) {
	cases := []string{
		"$VAR/file.txt",
		"%VAR%/file.txt",
		"${VAR}/file.txt",
	}
	for _, input := range cases {
		components, err := normalize(input)
		if err != nil {
			t.Fatalf("normalize(%q) returned unexpected error: %v", input, err)
		}
		if len(components) == 0 {
			t.Fatalf("normalize(%q) = no components, want at least one literal component", input)
		}
		first := components[0]
		if !strings.ContainsAny(first, "$%") {
			t.Fatalf("normalize(%q) first component = %q, want the literal, unexpanded env-var-shaped segment preserved verbatim", input, first)
		}
	}
}

// TestNormalizeAcceptsLegitimateDollarAndPercentFilenames is the paired
// positive test for 011.008-T: real filenames containing '$' or '%' (both
// legal on their native platforms -- e.g. Windows' own top-level
// "$Recycle.Bin" directory, and '%' as a legal POSIX filename byte) must
// still validate successfully. No refusal class is added by 011.008-T (J2:
// zero verdict change).
func TestNormalizeAcceptsLegitimateDollarAndPercentFilenames(t *testing.T) {
	cases := []string{
		"$Recycle.Bin/desktop.ini",
		"$WinREAgent/config",
		"reports/100%-complete.txt",
	}
	for _, input := range cases {
		components, err := normalize(input)
		if err != nil {
			t.Fatalf("normalize(%q) returned unexpected error: %v, want acceptance (no refusal class added)", input, err)
		}
		if len(components) == 0 {
			t.Fatalf("normalize(%q) = no components, want a valid component list", input)
		}
	}
}

func TestContainsDotDotSegment(t *testing.T) {
	cases := []struct {
		name string
		path string
		want bool
	}{
		{name: "windows-style traversal", path: `..\..\etc`, want: true},
		{name: "posix traversal", path: "../secret", want: true},
		{name: "safe relative path", path: "data/agent-rc.db", want: false},
		{name: "absolute path without traversal", path: "/var/lib/agent-rc.db", want: false},
		{name: "interior dots are not traversal", path: "data/.../agent-rc.db", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ContainsDotDotSegment(tc.path); got != tc.want {
				t.Fatalf("ContainsDotDotSegment(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

// TestClassifyCLIPath verifies the portable cli_path lexical classifier.
func TestClassifyCLIPath(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "copilot")
	cases := []struct {
		path string
		want CLIPathKind
	}{
		{"", CLIPathEmpty},
		{"copilot", CLIPathBare},
		{"copilot.exe", CLIPathBare},
		{`\\server\share\copilot.exe`, CLIPathUNCOrDevice},
		{"//server/share/copilot", CLIPathUNCOrDevice},
		{`\/server\share\copilot.exe`, CLIPathUNCOrDevice},
		{`/\server\share\copilot.exe`, CLIPathUNCOrDevice},
		{`\\?\C:\Tools\copilot.exe`, CLIPathUNCOrDevice},
		{`\\?\UNC\server\share\copilot.exe`, CLIPathUNCOrDevice},
		{`\\.\pipe\copilot`, CLIPathUNCOrDevice},
		{`\/.\pipe\copilot`, CLIPathUNCOrDevice},
		{`\??\C:\Tools\copilot.exe`, CLIPathUNCOrDevice},
		{"/??/C:/Tools/copilot.exe", CLIPathUNCOrDevice},
		{"C:copilot", CLIPathDriveRelative},
		{"d:bin/copilot", CLIPathDriveRelative},
		{".", CLIPathRelative},
		{"..", CLIPathRelative},
		{"./bin/copilot", CLIPathRelative},
		{`.\bin\copilot`, CLIPathRelative},
		{`..\x\copilot`, CLIPathRelative},
		{"bin/copilot", CLIPathRelative},
		{abs, CLIPathAbs},
	}
	for _, c := range cases {
		if got := ClassifyCLIPath(c.path); got != c.want {
			t.Errorf("ClassifyCLIPath(%q) = %d, want %d", c.path, got, c.want)
		}
	}
}

// TestResolveCLIPathConsolidatesAndHardensCases pins Unit 1.3 (085.003-T).
func TestResolveCLIPathConsolidatesAndHardensCases(t *testing.T) {
	dir := t.TempDir()
	writeFile := func(name string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("fixture\n"), mode); err != nil {
			t.Fatalf("create CLI fixture: %v", err)
		}
		return path
	}
	executable := writeFile("cli-fixture.exe", 0o755)
	bat := writeFile("direct.BaT", 0o755)
	cmd := writeFile("direct.CmD", 0o755)
	writeFile("path-batch.bat", 0o755)
	writeFile("path-batch.cmd", 0o755)
	canonical, err := filepath.EvalSymlinks(executable)
	if err != nil {
		t.Fatalf("canonical fixture: %v", err)
	}
	t.Setenv("PATH", dir)
	if runtime.GOOS == "windows" {
		t.Setenv("PATHEXT", ".EXE;.BAT;.CMD")
	}

	type resolverCase struct {
		name     string
		path     string
		want     string
		kind     CLIPathErrorKind
		cause    bool
		notExist bool
		linkTo   string
	}
	cases := []resolverCase{
		{name: "empty"},
		{name: "UNC", path: `\\server\share\cli.exe`, kind: CLIPathErrUNCOrDevice},
		{name: "portable UNC", path: "//server/share/cli", kind: CLIPathErrUNCOrDevice},
		{name: "device", path: `\\?\C:\Tools\cli.exe`, kind: CLIPathErrUNCOrDevice},
		{name: "NT device", path: `\??\C:\Tools\cli.exe`, kind: CLIPathErrUNCOrDevice},
		{name: "drive relative", path: "C:cli.exe", kind: CLIPathErrDriveRelative},
		{name: "relative slash", path: "./bin/cli", kind: CLIPathErrRelative},
		{name: "relative backslash", path: `bin\cli.exe`, kind: CLIPathErrRelative},
		{name: "dot", path: ".", kind: CLIPathErrRelative},
		{name: "dot dot", path: "..", kind: CLIPathErrRelative},
		{name: "missing absolute", path: filepath.Join(dir, "missing.exe"), kind: CLIPathErrNotFound, cause: true, notExist: true},
		{name: "directory", path: dir, kind: CLIPathErrNotRegular},
		{name: "absolute executable canonical", path: executable, want: canonical},
		{name: "PATH executable canonical", path: "cli-fixture.exe", want: canonical},
		{name: "PATH missing", path: "missing-cli-fixture-085.exe", kind: CLIPathErrLookPath, cause: true},
		{name: "symlink regular canonical", path: filepath.Join(dir, "link.exe"), want: canonical, linkTo: executable},
		{name: "ADS existing base", path: executable + ":stream", kind: CLIPathErrNotRegular},
		{name: "extra colon", path: executable + ":stream:extra", kind: CLIPathErrNotRegular},
		{name: "direct bat case insensitive", path: bat, kind: CLIPathErrBatchScript},
		{name: "direct cmd case insensitive", path: cmd, kind: CLIPathErrBatchScript},
		{name: "PATH bat", path: "path-batch.bat", kind: CLIPathErrBatchScript},
		{name: "PATH cmd", path: "path-batch.cmd", kind: CLIPathErrBatchScript},
		{name: "symlink batch target", path: filepath.Join(dir, "batch-target.exe"), kind: CLIPathErrBatchScript, linkTo: cmd},
		{name: "symlink batch input", path: filepath.Join(dir, "batch-input.CmD"), kind: CLIPathErrBatchScript, linkTo: executable},
	}
	if runtime.GOOS != "windows" {
		cases = append(cases, resolverCase{name: "Unix non executable", path: writeFile("nonexec", 0o644), kind: CLIPathErrNotExecutable})
	} else {
		cases = append(cases, resolverCase{name: "Windows ADS spelling", path: `C:\dir\copilot.exe:stream`, kind: CLIPathErrNotRegular})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer failCLIPathTaskStub(t)
			if tc.linkTo != "" {
				requireSymlinkOrFailClosed(t)
				if err := os.Symlink(tc.linkTo, tc.path); err != nil {
					t.Fatalf("create CLI symlink: %v", err)
				}
			}
			got, kind, err := ResolveCLIPath(tc.path)
			if got != tc.want || kind != tc.kind || (err != nil) != tc.cause {
				t.Fatalf("ResolveCLIPath(%q) = (%q, %d, %v), want (%q, %d, cause=%v)", tc.path, got, kind, err, tc.want, tc.kind, tc.cause)
			}
			if tc.notExist && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing path cause = %v, want os.ErrNotExist", err)
			}
			if got != "" && ClassifyCLIPath(got) != CLIPathAbs {
				t.Fatalf("resolved path %q is not a local absolute path", got)
			}
		})
	}
}

// TestResolveCLIPathRejectsOriginalBatchSuffixAfterPATHProbe pins rejection of
// configured batch suffixes even when Windows PATH probing appends .exe.
func TestResolveCLIPathRejectsOriginalBatchSuffixAfterPATHProbe(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires Windows LookPath PATHEXT probing")
	}

	for _, input := range []string{"tool.cmd", "tool.bat"} {
		t.Run(input, func(t *testing.T) {
			dir := t.TempDir()
			executable := filepath.Join(dir, input+".exe")
			if err := os.WriteFile(executable, []byte("fixture\n"), 0o755); err != nil {
				t.Fatalf("create CLI fixture: %v", err)
			}
			t.Setenv("PATH", dir)
			t.Setenv("PATHEXT", ".EXE;.BAT;.CMD")

			got, kind, err := ResolveCLIPath(input)
			if got != "" || kind != CLIPathErrBatchScript || err != nil {
				t.Fatalf("ResolveCLIPath(%q) = (%q, %d, %v), want (%q, CLIPathErrBatchScript=%d, nil)", input, got, kind, err, "", CLIPathErrBatchScript)
			}
		})
	}
}

// TestSanitizeCLIPathForMessageEscapesUnsafeRunes pins diagnostic safety without
// prescribing an escape notation; quoted diagnostics must stay on one line.
func TestSanitizeCLIPathForMessageEscapesUnsafeRunes(t *testing.T) {
	cases := []struct {
		name string
		path string
		safe bool
	}{
		{name: "empty", safe: true},
		{name: "printable", path: `C:\Program Files\cli.exe`, safe: true},
		{name: "printable Unicode", path: "/tools/café/cli", safe: true},
		{name: "invalid UTF8", path: "cli\xffpath"},
		{name: "control", path: "cli\x00\x1b\x7f\u0085path"},
		{name: "newline", path: "cli\n\r\tpath"},
		{name: "single quote", path: "cli'path"},
		{name: "bidi", path: "cli\u202e\u2066path"},
		{name: "format", path: "cli\u200b\u200dpath"},
		{name: "line separators", path: "cli\u2028\u2029path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer failCLIPathTaskStub(t)
			got := SanitizeCLIPathForMessage(tc.path)
			if tc.safe {
				if got != tc.path {
					t.Fatalf("safe path changed: got %q, want %q", got, tc.path)
				}
				return
			}
			if got == tc.path || !utf8.ValidString(got) {
				t.Fatalf("unsafe path not escaped as valid UTF8: %q", got)
			}
			if !strings.HasPrefix(got, "cli") || !strings.HasSuffix(got, "path") || len(got) <= len("clipath") {
				t.Fatalf("escape must preserve safe text and visibly encode unsafe content: %q", got)
			}
			for i, r := range got {
				if !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) {
					t.Fatalf("unsafe rune U+%04X remains in %q", r, got)
				}
				if r == '\'' {
					backslashes := 0
					for j := i - 1; j >= 0 && got[j] == '\\'; j-- {
						backslashes++
					}
					if backslashes%2 == 0 {
						t.Fatalf("unescaped single quote remains in %q", got)
					}
				}
			}
		})
	}
}

// failCLIPathTaskStub lets all harness scenarios report their intentional red
// marker rather than stopping the test binary at the first task-stub panic.
func failCLIPathTaskStub(t *testing.T) {
	t.Helper()
	if caught := recover(); caught != nil {
		marker, ok := caught.(string)
		if !ok || !strings.HasPrefix(marker, "not implemented: 085.003-T ") {
			t.Fatalf("unexpected panic: %v", caught)
		}
		t.Errorf("%s", marker)
	}
}
