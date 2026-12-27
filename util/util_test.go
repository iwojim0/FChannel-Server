package util

import "testing"

// The board renders a federated object under the short label RemoteShort
// produces, and the client shortURL mirrors exactly this output. Mitra and
// Pleroma object ids are uuids whose last path segment ends in a hyphen, so the
// shortener must keep producing the label instead of choking.
func TestRemoteShortFederatedUUID(t *testing.T) {
	cases := []struct {
		url  string
		want string
	}{
		{"http://peer.example/objects/01a2b848-003f-7851-bad1-4cd0a4da0e3a", "fobjects-4cd0a4da0e3a"},
		{"https://peer.example/objects/01a2b848-003f-7851-bad1-4cd0a4da0e3a", "fobjects-4cd0a4da0e3a"},
	}

	for _, c := range cases {
		if got := RemoteShort(c.url); got != c.want {
			t.Errorf("RemoteShort(%q) = %q, want %q", c.url, got, c.want)
		}
	}
}

func TestLocalShortBoardPost(t *testing.T) {
	if got := LocalShort("http://localhost:3010/board-a/V4RWNC1D"); got != "V4RWNC1D" {
		t.Errorf("LocalShort = %q, want V4RWNC1D", got)
	}
}
