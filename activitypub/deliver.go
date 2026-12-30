package activitypub

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
)

// RandomActivityID builds a unique, instance-scoped identifier for an
// outgoing activity. Standard implementations (Mitra, Mastodon) reject
// activities without an id.
//
// The base must yield an absolute URI (guide: "Identifiers are RFC-3986
// absolute URIs"). When the caller has not resolved an actor yet (e.g. the
// delete-from-password flow builds ObjectBase{Id} without an actor) fall back
// to the instance domain so a relative "/activity/..." reference is never
// emitted on the wire.
func RandomActivityID(actorID string) string {
	key, err := util.CreateKey(24)
	if err != nil {
		key = fmt.Sprint(time.Now().UnixNano())
	}

	base := actorID
	if base == "" {
		base = config.Domain
	}

	return base + "/activity/" + key
}

// DigestBody returns the base64 encoded SHA-256 digest value expected in the
// Digest header of signed POST requests.
func DigestBody(body []byte) string {
	sum := sha256.Sum256(body)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// DeliverSucceeded reports whether a delivery response counts as accepted.
// Standard implementations (Mitra, Mastodon) answer inbox deliveries with
// 202 Accepted; treating only 200 as success turns every delivery into a
// retry storm of duplicate activities.
func DeliverSucceeded(status int) bool {
	return status >= 200 && status < 300
}

// SignatureDate returns the IMF-fixdate timestamp for signed requests.
// Go's time.RFC1123 renders the literal "UTC" suffix, which strict verifiers
// (Mitra/Mastodon, chrono parse_from_rfc2822) reject; the HTTP canon is GMT.
func SignatureDate() string {
	return time.Now().UTC().Format("Mon, 02 Jan 2006 15:04:05 GMT")
}

// ResolveInbox resolves the delivery URL for an actor. It prefers the inbox
// property from the local database or the fetched remote actor document and
// only falls back to the legacy "id + /inbox" convention.
func ResolveInbox(actorID string) string {
	if local, err := GetActorFromDB(actorID); err == nil && local.Inbox != "" {
		return local.Inbox
	}

	if remote, err := GetActor(actorID); err == nil && remote.Inbox != "" {
		return remote.Inbox
	}

	return actorID + "/inbox"
}
