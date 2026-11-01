package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestPermissionCLIHardeningDocs085005 is the migration-first contract for
// Unit 1.5: graduate the shipped security boundaries into durable docs, without
// introducing or testing new production behavior. Patterns check concepts in
// their owning sections, not exact prose, wrapping, or Markdown emphasis.
func TestPermissionCLIHardeningDocs085005(t *testing.T) {
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read documentation %s: %v", path, err)
		}
		return string(data)
	}
	architecture := read(filepath.Join("..", "..", "docs", "design-docs", "intercom-go-backend-architecture.md"))
	reference := read(configReferencePath(t))

	type assertion struct {
		concept string
		pattern string
	}
	check := func(t *testing.T, section string, assertions []assertion) {
		t.Helper()
		// Ignore prose layout and emphasis, but retain punctuation in API names
		// and codepoint spellings.
		text := strings.ToLower(strings.Join(strings.Fields(
			strings.NewReplacer("`", "", "*", "").Replace(section)), " "))
		for _, a := range assertions {
			if !regexp.MustCompile(a.pattern).MatchString(text) {
				t.Errorf("not implemented: 085.005-T documentation contract: %s (missing pattern %q)", a.concept, a.pattern)
			}
		}
	}

	t.Run("summary_policy", func(t *testing.T) {
		check(t, permissionDocsSection085005(t, architecture, "5.2"), []assertion{
			{"§5.2 bounded urls: compatibility folding, not arbitrary-string normalization", `urls:.*(bounded|targeted|single.codepoint).*nfkc|nfkc.*(bounded|targeted|single.codepoint).*urls:`},
			{"§5.2 UTS #39 confusable-skeleton folding", `uts\s*#?\s*39.*(confusable|skeleton)|(confusable|skeleton).*uts\s*#?\s*39`},
			{"§5.2 interior invisible/blank/combining tolerance", `interior.*invisible.*blank.*combin|interior.*(skip|toler).*combin.*(invisible|blank)`},
			{"§5.2 ASCII spaces are not skipped inside urls:", `ascii spaces?.*(not skipped|not ignored|not folded|not.*skip|stop|break)|(?:not|never) skip.*ascii spaces?`},
			{"§5.2 fail-closed variation selectors", `fail.closed.*variation|variation.*fail.closed`},
			{"§5.2 emoji variation selector codepoints", `fe0e.*fe0f`},
			{"§5.2 supplementary variation selector range", `e0100.*e01ef`},
			{"§5.2 ZWJ and ZWNJ remain sanitized", `zwj.*zwnj|zwnj.*zwj`},
			{"§5.2 private-use Co policy", `\bco\b.*(private.use|pua)|(private.use|pua).*\bco\b`},
			{"§5.2 agent replacement U+FFFD and TUI escaped codepoints", `(agent|copilot).*u\+fffd.*tui.*<u\+xxxx>|tui.*<u\+xxxx>.*(agent|copilot).*u\+fffd`},
		})
	})

	t.Run("deny_feedback", func(t *testing.T) {
		check(t, permissionDocsSection085005(t, architecture, "6.1"), []assertion{
			{"§6.1 hub deny feedback sanitization", `hub.*(deny|denial).*feedback.*saniti|(?:deny|denial).*feedback.*hub.*saniti`},
			{"§6.1 feedback control/newline/separator/bidi/invisible/invalid UTF-8 classes", `control.*(newline|\\n).*separator.*(bidi|format).*invisible.*invalid.*utf.?8`},
			{"§6.1 sanitized feedback bounded to 1024 bytes", `(feedback|saniti).*1024 bytes|1024.byte.*feedback`},
			{"§6.1 adapter feedback defense in depth", `(adapter|copilot).*defen[cs]e.in.depth|defen[cs]e.in.depth.*(adapter|copilot)`},
		})
	})

	t.Run("cli_resolution", func(t *testing.T) {
		pathAssertions := []assertion{
			{"shared resolver", `pathsafe\.resolveclipath`},
			{"reparse canonicalization", `canonicalizereparse`},
			{"symlink/junction/mapped-drive canonicalization", `symlink.*junction.*mapped.drive`},
			{"canonical UNC/device target rejection", `canonical.{0,160}unc.{0,80}device.{0,160}reject|reject.{0,160}canonical.{0,160}unc.{0,80}device`},
			{"NTFS ADS and extra-colon rejection", `ntfs.*ads.*extra.colon|ads.*extra.colon.*ntfs`},
			{"original/resolved/canonical batch-script rejection", `original.*resolved.*canonical.*\.bat.*\.cmd|\.bat.*\.cmd.*original.*resolved.*canonical`},
			{"Unix execute-bit requirement", `(unix|posix).*(execut.*bit|0o111|0111)`},
		}
		sdkAssertions := []assertion{
			{"empty cli_path bypasses explicit helper", `empty.{0,120}(bypass|skip|does not call|without calling).{0,80}(resolveclipath|explicit.{0,30}(helper|resolv))|cli_path == "".{0,80}(bypass|skip)`},
			{"SDK environment/embedded/PATH resolution", `copilot_cli_path.*embedded.*path`},
			{"runtime status and version/protocol gates", `getstatus.*assertruntime|assertruntime.*getstatus`},
		}
		for _, number := range []string{"6.2", "8"} {
			section := permissionDocsSection085005(t, architecture, number)
			check(t, section, pathAssertions)
			check(t, section, sdkAssertions)
			check(t, section, []assertion{
				{"§" + number + " links SDK version pinning §7.2", `§7\.2|#72-version-pinning`},
			})
		}
		// The field description and Rule 5 both own the user-facing contract.
		for _, heading := range []string{"[copilot]", "Validation rules"} {
			section := permissionDocsSection085005(t, reference, heading)
			check(t, section, pathAssertions)
			check(t, section, sdkAssertions)
			check(t, section, []assertion{
				{"control-safe quoted CLI diagnostics", `sanitizeclipathformessage.*(quot|single)|control.safe.*quot|quot.*control.safe`},
			})
		}
		// Keep the existing validation-message contract authoritative; do not
		// duplicate its exact substrings into a second, drifting list.
		TestConfigReferenceCoversValidationMessages(t)
	})
}

// permissionDocsSection085005 extracts a heading and its descendants. Numbered
// architecture headings are selected by number; reference headings by title.
func permissionDocsSection085005(t *testing.T, doc, key string) string {
	t.Helper()
	lines := strings.Split(doc, "\n")
	start, depth := -1, 0
	for i, line := range lines {
		line = strings.TrimSpace(line)
		marks, title, ok := strings.Cut(line, " ")
		if !ok || !strings.HasPrefix(marks, "#") || strings.Trim(marks, "#") != "" {
			continue
		}
		title = strings.Trim(title, "`")
		if start >= 0 && len(marks) <= depth {
			return strings.Join(lines[start:i], "\n")
		}
		if title == key || strings.HasPrefix(title, key+" ") || strings.HasPrefix(title, key+". ") {
			start, depth = i, len(marks)
		}
	}
	if start < 0 {
		t.Fatalf("not implemented: 085.005-T documentation contract: missing section %q", key)
	}
	return strings.Join(lines[start:], "\n")
}
