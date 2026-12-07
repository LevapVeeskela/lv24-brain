package scrub

import (
	"strings"
	"testing"
)

// Tests for the review findings of WP1. Every value is synthetic.

// F4: Unix home names stop at whitespace; Windows profiles keep a space only
// when the path continues after it.
func TestHomePathNameEdges(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"unix stops at space", "/home/alicetest or /etc/ssh", "/home/<USER_1> or /etc/ssh"},
		{"unix space inside path is not a name", "/home/alice test/x", "/home/<USER_1> test/x"},
		{"windows space when path continues", `C:\Users\Jane Doe\x`, `C:\Users\<USER_1>\x`},
		{"windows space at the end", `C:\Users\alicetest and more`, `C:\Users\<USER_1> and more`},
	})
	if got := HomeNames("/home/alicetest or /etc/ssh"); strings.Join(got, ",") != "alicetest" {
		t.Fatalf("HomeNames = %q", got)
	}
	if got := HomeNames(`C:\Users\Jane Doe\x`); strings.Join(got, ",") != "jane doe" {
		t.Fatalf("HomeNames windows = %q", got)
	}
}

// F4 end to end: a name learned from a path is replaced as a word elsewhere,
// and the word after the path is not learned.
func TestLearnedHomeNameReplacesTheWordOnly(t *testing.T) {
	names := HomeNames("/home/alicetest or /etc/ssh")
	got, _, _ := scrubText(Options{KnownUsers: names}, "ask alicetest about it, or not")
	if got != "ask <USER_1> about it, or not" {
		t.Fatalf("got %q", got)
	}
}

// F5: service and OS account names are not learned, not replaced as words,
// and stay inside paths.
func TestGenericAccountNamesStay(t *testing.T) {
	text := "/home/node/app and /home/ubuntu/x run Node.js 22 on the dev server; git@example.org"
	names := HomeNames(text)
	if len(names) != 0 {
		t.Fatalf("HomeNames = %q, want none", names)
	}
	opts := Options{
		KnownUsers: []string{"node", "ubuntu", "ec2-user", "www-data", "vscode", "admin"},
		KnownHosts: []string{"dev", "server", "desktop", "laptop", "home", "work", "docker"},
	}
	got, _, report := scrubText(opts, "/home/node/app runs Node.js 22 at home and work on the dev server via docker")
	if got != "/home/node/app runs Node.js 22 at home and work on the dev server via docker" || report.Replacements != 0 {
		t.Fatalf("got %q (%d)", got, report.Replacements)
	}
}

// F6: more home path forms, and the host of a UNC path.
func TestMoreHomePathForms(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"wsl mount", "/mnt/c/Users/alicetest/src", "/mnt/c/Users/<USER_1>/src"},
		{"git bash", "/c/Users/alicetest/src", "/c/Users/<USER_1>/src"},
		{"silverblue", "/var/home/alicetest/x", "/var/home/<USER_1>/x"},
		{"lowercase users", "/users/alicetest/x", "/users/<USER_1>/x"},
		{"documents and settings", `C:\Documents and Settings\alicetest\Desktop`, `C:\Documents and Settings\<USER_1>\Desktop`},
		{"unc home", `\\fileserver01\profiles\Users\alicetest\x`, `\\<HOST_1>\profiles\Users\<USER_1>\x`},
		{"unc share only", `copy to \\fileserver01\builds\out`, `copy to \\<HOST_1>\builds\out`},
		{"unc json escaped", `"\\\\fileserver01\\profiles\\Users\\alicetest"`, `"\\\\<HOST_1>\\profiles\\Users\\<USER_1>"`},
		{"drive path is not unc", `"C:\\Users\\alicetest\\x"`, `"C:\\Users\\<USER_1>\\x"`},
		{"generic unc host kept", `\\server\share\x`, `\\server\share\x`},
	})
}

// F7: the user of a URL's user-info becomes <USER_n>, with or without a
// password and with or without a top-level domain.
func TestURLUserInfo(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"user and password", fake("https://alicetest:", "s3cr3tPassw0rd", "@git.example.org/x"), "https://<USER_1>:<SECRET_1>@git.example.org/x"},
		{"user only", "https://alicetest@git.example.org/x", "https://<USER_1>@git.example.org/x"},
		{"user only no tld", "ssh://alicetest@buildbox:2222/repo", "ssh://<USER_1>@buildbox:2222/repo"},
		{"user and password no tld", fake("ftp://alicetest:", "s3cr3tPassw0rd", "@nas/x"), "ftp://<USER_1>:<SECRET_1>@nas/x"},
		{"generic git user kept", "ssh://git@git.example.org/x.git", "ssh://git@git.example.org/x.git"},
		{"no user info", "https://git.example.org/x", "https://git.example.org/x"},
	})
}

// F8: a fragment with key=value pairs is dropped; a plain anchor stays.
func TestURLFragment(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"oauth fragment", "https://app.example.org/cb#state=xyz&code=abc", "https://app.example.org/cb"},
		{"plain anchor", "https://docs.example.org/guide#installation", "https://docs.example.org/guide#installation"},
		{"query and anchor", "https://docs.example.org/guide?x=1#installation", "https://docs.example.org/guide"},
	})
}

// F10: e-mail and phone edges.
func TestEmailAndPhoneEdges(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"email glued to cyrillic", "почтаalice@example.com", "почта<EMAIL_1>"},
		{"email followed by cyrillic", "alice@example.comпишите", "<EMAIL_1>пишите"},
		{"encoded at sign", "mailto?to=x and alice%40example.com", "mailto?to=x and <EMAIL_1>"},
		{"encoded and plain are one value", "alice%40example.com alice@example.com", "<EMAIL_1> <EMAIL_1>"},
		{"dot before plus", "тел.+1 202 555 0143", "тел.<PHONE_1>"},
		{"trunk spaces", "8 912 555-01-43", "<PHONE_1>"},
		{"trunk dashes", "8-029-555-01-43", "<PHONE_1>"},
		{"double zero", "0049 30 5550143", "<PHONE_1>"},
		{"version is not a trunk number", "v8 912", "v8 912"},
	})
}

// F11: a literal placeholder anywhere in the example is reserved before the
// first field is numbered.
func TestReserveAcrossFields(t *testing.T) {
	s := New(Options{})
	ex := s.Begin("note")
	ex.Reserve("title=alice@example.com body=see <EMAIL_1> earlier")
	title := ex.String("title", "alice@example.com")
	body := ex.String("body", "see <EMAIL_1> earlier")
	_ = ex.End()
	if title != "<EMAIL_2>" || body != "see <EMAIL_1> earlier" {
		t.Fatalf("title=%q body=%q", title, body)
	}
}

// F12: a longer known name rejected at a word edge does not hide a shorter
// one inside it.
func TestShorterKnownNameInsideRejectedLongerOne(t *testing.T) {
	got, _, _ := scrubText(Options{KnownUsers: []string{"dev-alice", "alicetest"}}, "mydev-alicetest and dev-alice")
	if got != "mydev-<USER_1> and <USER_2>" {
		t.Fatalf("got %q", got)
	}
}

// F14: hex-letter identifiers with two groups are not IPv6.
func TestIPv6HexIdentifiers(t *testing.T) {
	runDetectorCases(t, Options{}, []detectorCase{
		{"two hex-letter groups", "Abc::Def and dead::beef", "Abc::Def and dead::beef"},
		{"digit makes it an address", "fe80::1%eth0 here", "<IPV6_1> here"},
		{"three letter groups", "fd00:abcd:ef::cafe", "<IPV6_1>"},
	})
}

// F15: matches of dropped examples are counted apart from replacements.
func TestDroppedMatchesCountedApart(t *testing.T) {
	s := New(Options{Strict: true})
	kept := s.Begin("note")
	kept.String("body", "alice@example.com")
	_ = kept.End()
	dropped := s.Begin("note")
	dropped.String("body", "bob@example.org used "+fakeToken)
	_ = dropped.End()
	r := s.Report()
	if r.Replacements != 1 || r.Detectors[KindEmail] != 1 || r.Detectors[KindSecret] != 0 {
		t.Fatalf("kept counts = %+v", r)
	}
	if r.DroppedMatches != 2 || r.DroppedDetectors[KindSecret] != 1 || r.DroppedDetectors[KindEmail] != 1 {
		t.Fatalf("dropped counts = %+v", r)
	}
	sec := r.Sections["note"]
	if sec.Fields["body"] != 1 || sec.DroppedDetectors[KindSecret] != 1 || sec.Changed != 1 || sec.Dropped != 1 {
		t.Fatalf("section = %+v", sec)
	}
	var text strings.Builder
	r.RemappedIDs = 3
	_ = r.WriteText(&text, "lines")
	if !strings.HasPrefix(text.String(), "scrub (strict): 1 replacements in 1 of 2 lines; 1 dropped (2 matches); 3 ids remapped\n") {
		t.Fatalf("text = %q", text.String())
	}
}
