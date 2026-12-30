package activitypub

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
	"github.com/gofiber/fiber/v2"
)

const mastodonNote = `{
  "@context": ["https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1"],
  "id": "https://example.social/users/alice/statuses/109236017026",
  "type": "Note",
  "inReplyTo": "https://other.example/posts/99",
  "published": "2025-01-01T00:00:00Z",
  "url": "https://example.social/@alice/109236017026",
  "attributedTo": {"type": "Person", "id": "https://example.social/users/alice", "name": "alice"},
  "to": ["https://www.w3.org/ns/activitystreams#Public"],
  "cc": ["https://example.social/users/alice/followers", "https://example.social/users/bob"],
  "content": "<p>hello world</p>",
  "attachment": [],
  "tag": [],
  "replies": "https://example.social/users/alice/statuses/109236017026/replies"
}`

func TestMastodonNoteNormalizes(t *testing.T) {
	note, err := GetObjectFromJson([]byte(mastodonNote))
	if err != nil {
		t.Fatal(err)
	}

	if note.Type != "Note" || note.Id != "https://example.social/users/alice/statuses/109236017026" {
		t.Fatalf("id/type lost: %+v", note)
	}

	if note.AttributedTo != "https://example.social/users/alice" {
		t.Fatalf("object attributedTo did not reduce to IRI, got %q", note.AttributedTo)
	}

	if note.Replies.Id != "https://example.social/users/alice/statuses/109236017026/replies" {
		t.Fatalf("string replies did not normalize into {id}: %+v", note.Replies)
	}

	if len(note.InReplyTo) != 1 || note.InReplyTo[0].Id != "https://other.example/posts/99" {
		t.Fatalf("string inReplyTo did not normalize: %+v", note.InReplyTo)
	}

	if len(note.To) != 1 || note.To[0] != "https://www.w3.org/ns/activitystreams#Public" {
		t.Fatalf("to array lost: %+v", note.To)
	}

	if len(note.Cc) != 2 {
		t.Fatalf("cc array lost: %+v", note.Cc)
	}

	if len(note.Url) != 1 || note.Url[0].Href != "https://example.social/@alice/109236017026" {
		t.Fatalf("string url did not normalize: %+v", note.Url)
	}
}

func TestObjectUnmarshalIsIdempotentOnLegacy(t *testing.T) {
	legacy := `{"type":"Announce","actor":"http://localhost:8081/actor/4","content":"hi","to":["https://www.w3.org/ns/activitystreams#Public"],"preview":{"id":"http://localhost:8081/media/1.png"}}`

	out, err := normalizeObjectJSON([]byte(legacy))
	if err != nil {
		t.Fatal(err)
	}

	if string(out) != legacy {
		t.Fatalf("normalization rewrote a legacy document:\n%s", out)
	}

	var obj ObjectBase
	if err := json.Unmarshal([]byte(legacy), &obj); err != nil {
		t.Fatal(err)
	}

	if obj.Type != "Announce" || obj.Actor != "http://localhost:8081/actor/4" || len(obj.To) != 1 {
		t.Fatalf("legacy document shape lost: %+v", obj)
	}

	if obj.Preview == nil || obj.Preview.Id != "http://localhost:8081/media/1.png" {
		t.Fatalf("legacy preview dropped: %+v", obj.Preview)
	}
}

func TestStringObjectNormalizesToId(t *testing.T) {
	var obj ObjectBase
	if err := json.Unmarshal([]byte(`{"type":"Announce","actor":"https://example.social/actor","object":"https://example.social/posts/1"}`), &obj); err != nil {
		t.Fatal(err)
	}

	if obj.Object == nil || obj.Object.Id != "https://example.social/posts/1" {
		t.Fatalf("string object not resolved: %+v", obj.Object)
	}
}

func TestLitepubObjectParsesArrayAudience(t *testing.T) {
	// Pleroma (litepub) sends the addressing fields, including "bcc", as arrays
	// even when empty. Bcc is []string like To/Cc/Bto, and normalization promotes
	// a scalar bcc to an array, so an empty "bcc":[] parses instead of the
	// inbox 500 "cannot unmarshal array into Go struct field ...bcc of type string".
	note := `{
  "@context": ["https://www.w3.org/ns/activitystreams", "http://pleroma.example/schemas/litepub-0.1.jsonld", {"@language": "und"}],
  "type": "Note",
  "id": "http://pleroma.example/objects/01a2b95a-4a30-7960-bf52-c7efb8bf351d",
  "attributedTo": "http://pleroma.example/users/iwojima",
  "inReplyTo": "http://fchan.example/fedi/DJNNXPRF",
  "content": "<p>hello from pleroma</p>",
  "to": ["https://www.w3.org/ns/activitystreams#Public", "http://fchan.example/fedi"],
  "cc": [],
  "bcc": [],
  "bto": []
}`

	obj, err := GetObjectFromJson([]byte(note))
	if err != nil {
		t.Fatal(err)
	}

	if obj.Bcc == nil {
		t.Fatalf("bcc [] should parse to an empty slice, got nil")
	}

	if len(obj.Bcc) != 0 {
		t.Fatalf("empty bcc array not preserved: %+v", obj.Bcc)
	}

	if len(obj.To) != 2 {
		t.Fatalf("to array lost: %+v", obj.To)
	}
}

func TestLitepubScalarBccNormalizesToArray(t *testing.T) {
	// A scalar "bcc" (some implementations) is promoted to a one-element array
	// by normalization, matching how scalar to/cc/bto are handled.
	note := `{"@context":"https://www.w3.org/ns/activitystreams","type":"Note","id":"http://x/objects/1","content":"hi","bcc":"http://x/users/hidden"}`

	obj, err := GetObjectFromJson([]byte(note))
	if err != nil {
		t.Fatal(err)
	}

	if len(obj.Bcc) != 1 || obj.Bcc[0] != "http://x/users/hidden" {
		t.Fatalf("scalar bcc did not normalize into an array: %+v", obj.Bcc)
	}
}

func TestAcceptFollowTargetsFollower(t *testing.T) {
	follow := Activity{}
	follow.Type = "Follow"
	follow.Id = "https://mitra.example/activities/follow/1"
	follow.Actor = &Actor{Id: "https://mitra.example/actors/alice"}
	follow.Object = ObjectBase{Actor: "http://localhost:8081/actor/20"}

	result := follow.AcceptFollow()

	if len(result.To) != 1 || result.To[0] != "https://mitra.example/actors/alice" {
		t.Fatalf("accept must be addressed to follower, to=%v", result.To)
	}

	if result.Id == "" {
		t.Fatal("accept activity missing id")
	}

	if result.Actor == nil || result.Actor.Id != "http://localhost:8081/actor/20" {
		t.Fatalf("accept actor must be the board, got %+v", result.Actor)
	}

	if result.Object.Object == nil || result.Object.Object.Type != "Follow" {
		t.Fatal("accept must embed the follow")
	}

	if result.Object.Object.Id != follow.Id {
		t.Fatalf("embedded follow must carry the request id, got %q", result.Object.Object.Id)
	}
}

func TestStandardFollowHasIriObject(t *testing.T) {
	follow := Activity{}
	follow.Id = "http://localhost:8081/actor/20/activity/1"
	follow.Type = "Follow"
	follow.Actor = &Actor{Id: "http://localhost:8081/actor/20"}
	follow.Object = ObjectBase{Actor: "https://mitra.example/actors/bob"}

	out, err := marshalActivityFor(follow, true)
	if err != nil {
		t.Fatal(err)
	}

	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}

	if obj, ok := m["object"].(string); !ok || obj != "https://mitra.example/actors/bob" {
		t.Fatalf("standard Follow object must be an IRI string, got %T: %v", m["object"], m["object"])
	}

	if m["id"] != "http://localhost:8081/actor/20/activity/1" {
		t.Fatalf("standard Follow must carry id, got %v", m["id"])
	}
}

func TestStandardAcceptEmbedsFollow(t *testing.T) {
	follow := Activity{}
	follow.Type = "Follow"
	follow.Id = "https://mitra.example/activities/follow/1"
	follow.Actor = &Actor{Id: "https://mitra.example/actors/alice"}
	follow.Object = ObjectBase{Actor: "http://localhost:8081/actor/20"}

	accept := follow.AcceptFollow()

	out, err := marshalActivityFor(accept, true)
	if err != nil {
		t.Fatal(err)
	}

	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}

	obj, ok := m["object"].(map[string]any)
	if !ok {
		t.Fatalf("standard Accept must embed Follow object, got %T", m["object"])
	}

	if obj["type"] != "Follow" || obj["id"] != follow.Id {
		t.Fatalf("embedded follow wrong: %v", obj)
	}

	if obj["actor"] != "https://mitra.example/actors/alice" || obj["object"] != "http://localhost:8081/actor/20" {
		t.Fatalf("embedded follow actor/object wrong: %v", obj)
	}
}

func TestLegacyMarshalUnchanged(t *testing.T) {
	announce := Activity{}
	announce.AtContext.Context = "https://www.w3.org/ns/activitystreams"
	announce.Type = "Announce"
	announce.Actor = &Actor{Id: "http://localhost:8081/actor/4"}
	announce.Object = ObjectBase{
		Type:         "Note",
		Id:           "http://localhost:8081/actor/4/post/1",
		Actor:        "http://localhost:8081/actor/4",
		AttributedTo: "gus",
		Name:         "thread",
		Content:      "text",
		To:           []string{"https://www.w3.org/ns/activitystreams#Public"},
	}

	outLegacy, err := marshalActivityFor(announce, false)
	if err != nil {
		t.Fatal(err)
	}

	legacy, err := marshalActivityFor(announce, false)
	if err != nil {
		t.Fatal(err)
	}

	if string(outLegacy) != string(legacy) {
		t.Fatal("legacy marshal is not deterministic")
	}

	var decoded map[string]interface{}
	if err := json.Unmarshal(outLegacy, &decoded); err != nil {
		t.Fatal(err)
	}

	obj, ok := decoded["object"].(map[string]interface{})
	if !ok {
		t.Fatalf("legacy announce object missing: %v", decoded)
	}

	if obj["attributedTo"] != "http://localhost:8081/actor/4" {
		t.Fatalf("anonymous poster name leaked into legacy AP: %v", obj["attributedTo"])
	}

	if strings.Contains(string(outLegacy), "gus") {
		t.Fatalf("legacy AP carried postername: %s", outLegacy)
	}
}

func TestStandardAnnounceHasIriObject(t *testing.T) {
	board := Actor{Id: "http://localhost:8081/actor/5"}

	announce := StandardAnnounce(board, "http://localhost:8081/actor/9/post/57", []string{"https://mitra.example/actors/carol"})

	out, err := marshalActivityFor(announce, true)
	if err != nil {
		t.Fatal(err)
	}

	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}

	if m["type"] != "Announce" || m["object"] != "http://localhost:8081/actor/9/post/57" {
		t.Fatalf("standard Announce must reference note by IRI: %v", m)
	}

	if m["actor"] != "http://localhost:8081/actor/5" || m["id"] == nil || m["id"] == "" {
		t.Fatalf("standard Announce must carry actor and id: %v", m)
	}
}

func TestStandardObjectAttributesBoard(t *testing.T) {
	note := ObjectBase{}
	note.Type = "Note"
	note.Id = "http://localhost:8081/actor/4/post/123"
	note.Actor = "http://localhost:8081/actor/4"
	note.AttributedTo = "gus"
	note.TripCode = "secret"
	note.Alias = "cc:RU id:secret"
	note.Bcc = []string{"https://example.test/hidden"}
	note.Content = "hello"

	m := standardObject(note)

	if m["attributedTo"] != "http://localhost:8081/actor/4" {
		t.Fatalf("anonymous post must be attributed to board, got %v", m["attributedTo"])
	}

	if m["audience"] != "http://localhost:8081/actor/4" {
		t.Fatalf("audience must be community actor, got %v", m["audience"])
	}

	for _, key := range []string{"postername", "tripcode", "alias", "bcc"} {
		if _, ok := m[key]; ok {
			t.Fatalf("%s must not be exposed, got %v", key, m[key])
		}
	}
}

func TestStandardObjectKeepsRemoteAuthorIRI(t *testing.T) {
	note := ObjectBase{}
	note.Type = "Note"
	note.Id = "http://localhost:8081/fedi/remote"
	note.Actor = "http://localhost:8081/fedi"
	note.AttributedTo = "http://mitra.example/actors/alice"
	note.Content = "hello"

	m := standardObject(note)

	if m["attributedTo"] != "http://mitra.example/actors/alice" {
		t.Fatalf("remote author IRI must be preserved, got %v", m["attributedTo"])
	}
}

func TestMarshalActivityStripsPrivateFields(t *testing.T) {
	act := Activity{}
	act.Type = "Create"
	act.Actor = &Actor{Id: "http://localhost:8081/actor/4"}
	act.Bto = []string{"http://localhost:8081/hidden"}
	act.Object = ObjectBase{
		Type:         "Note",
		Id:           "http://localhost:8081/actor/4/post/123",
		Actor:        "http://localhost:8081/actor/4",
		AttributedTo: "gus",
		Content:      "hello",
		Alias:        "id:secret",
		TripCode:     "secret",
		Bcc:          []string{"http://localhost:8081/hidden"},
	}

	for _, standard := range []bool{false, true} {
		out, err := marshalActivityFor(act, standard)
		if err != nil {
			t.Fatal(err)
		}

		s := string(out)
		for _, want := range []string{"gus", "secret", "hidden", "tripcode", "alias", "bto", "bcc"} {
			if strings.Contains(s, want) {
				t.Fatalf("standard=%v leaked %q: %s", standard, want, s)
			}
		}
	}
}

func TestActorParsesMitraDocument(t *testing.T) {
	doc := []byte(`{"@context":"https://www.w3.org/ns/activitystreams","type":"Person","id":"https://mitra.example/actors/01HX","preferredUsername":"alice","inbox":"https://mitra.example/inbox/01HX","outbox":"https://mitra.example/outbox/01HX","endpoints":{"sharedInbox":"https://mitra.example/inbox/shared"},"publicKey":{"id":"https://mitra.example/actors/01HX#main-key","owner":"https://mitra.example/actors/01HX","publicKeyPem":"-----BEGIN-----"}}`)

	actor, err := GetActorFromJson(doc)
	if err != nil {
		t.Fatal(err)
	}

	if actor.Id != "https://mitra.example/actors/01HX" || actor.PreferredUsername != "alice" {
		t.Fatalf("bad parse: %+v", actor)
	}

	if actor.Endpoints == nil || actor.Endpoints.SharedInbox != "https://mitra.example/inbox/shared" {
		t.Fatalf("sharedInbox not parsed: %+v", actor.Endpoints)
	}

	if actor.PublicKey.Id == "" || actor.PublicKey.PublicKeyPem == "" {
		t.Fatalf("publicKey not parsed: %+v", actor.PublicKey)
	}
}

func TestActorParsesArrayContext(t *testing.T) {
	doc := []byte(`{"@context":["https://www.w3.org/ns/activitystreams","https://w3id.org/security/v1",{"to":{"@id":"to","@type":"@id"}}],"type":"Person","id":"https://mitra.example/actors/01HX","inbox":"https://mitra.example/inbox/01HX","publicKey":{"id":"https://mitra.example/actors/01HX#main-key","publicKeyPem":"-----BEGIN-----"}}`)

	actor, err := GetActorFromJson(doc)
	if err != nil {
		t.Fatal(err)
	}

	if actor.Id != "https://mitra.example/actors/01HX" || actor.Context != "https://www.w3.org/ns/activitystreams" {
		t.Fatalf("array @context not handled: %+v", actor)
	}
}

func TestCollectionParsesMastodonFollowerPage(t *testing.T) {
	page := []byte(`{"@context":["https://www.w3.org/ns/activitystreams","https://w3id.org/security/v1"],"id":"https://mastodon.example/users/alice/followers","type":"OrderedCollection","totalItems":2,"orderedItems":["https://other.example/users/bob","https://third.example/actors/carol"]}`)

	var coll Collection
	if err := json.Unmarshal(page, &coll); err != nil {
		t.Fatal(err)
	}

	if coll.Type != "OrderedCollection" || coll.TotalItems != 2 {
		t.Fatalf("collection header lost: %+v", coll)
	}

	if len(coll.OrderedItems) != 2 || coll.OrderedItems[0].Id != "https://other.example/users/bob" {
		t.Fatalf("string items not resolved: %+v", coll.OrderedItems)
	}
}

// TestSocialCollectionReadableViaEntries guards the manage/admin UI regression:
// the following/followers collections are served as AS2 OrderedCollections with
// orderedItems, so consumers must read them through Entries(), not the legacy
// Items field, or the subscribed/followers lists render empty.
func TestSocialCollectionReadableViaEntries(t *testing.T) {
	page := []byte(`{"@context":["https://www.w3.org/ns/activitystreams","https://w3id.org/security/v1"],"id":"http://localhost:3010/board-c/following","type":"OrderedCollection","totalItems":2,"orderedItems":["http://localhost:3020/board-d","http://localhost:3030/board-e"]}`)

	var coll Collection
	if err := json.Unmarshal(page, &coll); err != nil {
		t.Fatal(err)
	}

	if len(coll.Items) != 0 {
		t.Fatalf("expected legacy Items to be empty for standard dialect, got %+v", coll.Items)
	}

	entries := coll.Entries()
	if len(entries) != 2 {
		t.Fatalf("Entries() lost orderedItems dialect: %+v", entries)
	}

	if entries[0].Id != "http://localhost:3020/board-d" || entries[1].Id != "http://localhost:3030/board-e" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}

// TestRandomActivityIDIsAbsolute guards guide "Identifiers are RFC-3986
// absolute URIs": an activity id must never fall back to a relative
// "/activity/..." reference, even when the caller has not resolved an actor
// (the delete-from-password flow built ObjectBase{Id} without an actor).
func TestRandomActivityIDIsAbsolute(t *testing.T) {
	originalDomain := config.Domain
	config.Domain = "http://localhost:8081"
	defer func() { config.Domain = originalDomain }()

	if got := RandomActivityID("http://localhost:8081/fedi"); !strings.HasPrefix(got, "http://localhost:8081/fedi/activity/") {
		t.Fatalf("actor-scoped id is not absolute: %q", got)
	}

	got := RandomActivityID("")
	if strings.HasPrefix(got, "/") {
		t.Fatalf("activity id fell back to a relative reference: %q", got)
	}
	if !strings.HasPrefix(got, "http://localhost:8081/activity/") {
		t.Fatalf("empty-actor id did not fall back to the instance domain: %q", got)
	}
}

// TestStandardNoteSubjectDropsName guards snac2 compatibility: a board post
// subject is carried in ObjectBase.Name (AS2 "name"), which snac2 hides (reads
// as a Question vote) and Mastodon renders as a spoiler. standardObject must
// drop the overloaded "name" and render the subject as a visible heading in
// content, leaving the body intact.
func TestStandardNoteSubjectDropsName(t *testing.T) {
	note := ObjectBase{
		Id:      "http://localhost:8081/fedi/ABC",
		Type:    "Note",
		Actor:   "http://localhost:8081/fedi",
		Name:    "my <b>subject</b>",
		Content: "hello",
	}

	doc := standardObject(note)

	if _, ok := doc["name"]; ok {
		t.Fatalf("standard Note must not carry AS2 name, got %v", doc["name"])
	}

	content, _ := doc["content"].(string)
	if !strings.Contains(content, "<strong>my &lt;b&gt;subject&lt;/b&gt;</strong>") {
		t.Fatalf("subject not rendered as an escaped heading in content: %q", content)
	}
	if !strings.Contains(content, "hello") {
		t.Fatalf("body content lost when adding subject: %q", content)
	}
}

func TestCollectionKeepsActorObject(t *testing.T) {
	doc := []byte(`{"@context":"https://www.w3.org/ns/activitystreams","type":"OrderedCollection","actor":{"type":"Service","id":"http://localhost:8081/fedi","name":"fedi"},"totalItems":1}`)

	var coll Collection
	if err := json.Unmarshal(doc, &coll); err != nil {
		t.Fatal(err)
	}

	if coll.Actor.Id != "http://localhost:8081/fedi" || coll.Actor.Name != "fedi" {
		t.Fatalf("embedded actor object lost: %+v", coll.Actor)
	}
}

func TestCollectionParsesNoteWithActorIRI(t *testing.T) {
	doc := []byte(`{"@context":"https://www.w3.org/ns/activitystreams","type":"Note","id":"http://localhost/fedi/Y5OQZG8Z","actor":"http://localhost/fedi"}`)

	var coll Collection
	if err := json.Unmarshal(doc, &coll); err != nil {
		t.Fatal(err)
	}

	if coll.Actor.Id != "http://localhost/fedi" {
		t.Fatalf("top-level actor IRI lost: %+v", coll.Actor)
	}
}

func TestCollectionParsesActorIRIArray(t *testing.T) {
	doc := []byte(`{"@context":"https://www.w3.org/ns/activitystreams","type":"Note","id":"http://localhost/fedi/Y5OQZG8Z","actor":["http://localhost/fedi","http://example.test/board"]}`)

	var coll Collection
	if err := json.Unmarshal(doc, &coll); err != nil {
		t.Fatal(err)
	}

	if coll.Actor.Id != "http://localhost/fedi" {
		t.Fatalf("first actor IRI from array lost: %+v", coll.Actor)
	}
}

func TestStandardObjectOmitsActor(t *testing.T) {
	post := ObjectBase{
		Type:         "Note",
		Id:           "http://localhost/fedi/Y5OQZG8Z",
		Actor:        "http://localhost/fedi",
		AttributedTo: "http://example.test/users/alice",
		Content:      "test",
	}

	doc := standardObject(post)

	if _, ok := doc["actor"]; ok {
		t.Fatalf("standard note document carries actor: %+v", doc)
	}

	if doc["attributedTo"] != "http://example.test/users/alice" || doc["audience"] != "http://localhost/fedi" {
		t.Fatalf("remote author or board audience lost: %+v", doc)
	}

	if _, ok := doc["postername"]; ok {
		t.Fatalf("postername must not be exposed: %+v", doc)
	}
}

func TestStandardObjectEmitsMentionForRemoteRecipient(t *testing.T) {
	oldDomain := config.Domain
	config.Domain = "http://fchan.example"
	defer func() { config.Domain = oldDomain }()

	remote := "http://pleroma.example/users/alice"
	obj := ObjectBase{
		Type:    "Note",
		Id:      "http://fchan.example/fedi/AAA",
		Actor:   "http://fchan.example/fedi",
		Content: "reply",
		To:      []string{publicAddress, remote},
	}

	doc := standardObject(obj)

	tags, ok := doc["tag"].([]interface{})
	if !ok || len(tags) != 1 {
		t.Fatalf("remote recipient did not emit one Mention tag: %+v", doc["tag"])
	}

	tag, ok := tags[0].(map[string]interface{})
	if !ok || tag["type"] != "Mention" || tag["href"] != remote {
		t.Fatalf("bad Mention tag: %+v", tags[0])
	}

	if tag["name"] != "@alice@pleroma.example" {
		t.Fatalf("bad Mention name: %v", tag["name"])
	}

	content, ok := doc["content"].(string)
	if !ok {
		t.Fatalf("content is not a string: %T", doc["content"])
	}

	if !strings.Contains(content, `class="u-url mention"`) || !strings.Contains(content, remote) {
		t.Fatalf("standard content lost the visible mention: %q", content)
	}

	if !strings.Contains(content, "<p>reply</p>") {
		t.Fatalf("original board content lost from standard content: %q", content)
	}
}

func TestStandardObjectDoesNotMentionLocalBoard(t *testing.T) {
	oldDomain := config.Domain
	config.Domain = "http://fchan.example"
	defer func() { config.Domain = oldDomain }()

	obj := ObjectBase{
		Type:    "Note",
		Id:      "http://fchan.example/fedi/AAA",
		Actor:   "http://fchan.example/fedi",
		Content: "local thread",
		To:      []string{publicAddress, "http://fchan.example/fedi"},
	}

	doc := standardObject(obj)

	if _, ok := doc["tag"]; ok {
		t.Fatalf("local board addressed without a remote actor must not emit tags: %+v", doc["tag"])
	}

	if content, _ := doc["content"].(string); strings.Contains(content, "u-url mention") {
		t.Fatalf("local board addressed without a remote actor must not mention itself: %q", content)
	}
}

func TestStandardObjectPreservesExistingMention(t *testing.T) {
	oldDomain := config.Domain
	config.Domain = "http://fchan.example"
	defer func() { config.Domain = oldDomain }()

	remote := "http://pleroma.example/users/alice"
	obj := ObjectBase{
		Type:  "Note",
		Id:    "http://fchan.example/fedi/AAA",
		Actor: "http://fchan.example/fedi",
		To:    []string{remote},
		Tag: []ObjectBase{
			{Type: "Mention", Href: remote, Name: "@alice@pleroma.example"},
		},
	}

	doc := standardObject(obj)

	tags, ok := doc["tag"].([]interface{})
	if !ok || len(tags) != 1 {
		t.Fatalf("existing Mention tag was not preserved exactly once: %+v", doc["tag"])
	}

	tag := tags[0].(map[string]interface{})
	if tag["href"] != remote {
		t.Fatalf("wrong Mention tag preserved: %+v", tag)
	}
}

func TestStandardObjectEmitsLinkForQuoteLink(t *testing.T) {
	oldDomain := config.Domain
	config.Domain = "http://fchan.example"
	defer func() { config.Domain = oldDomain }()

	quoted := "http://pleroma.example/objects/01a2b3c4"
	obj := ObjectBase{
		Type:    "Note",
		Id:      "http://fchan.example/fedi/AAA",
		Actor:   "http://fchan.example/fedi",
		Content: ">>" + quoted + " quoted this",
	}

	doc := standardObject(obj)

	tags, ok := doc["tag"].([]interface{})
	if !ok || len(tags) != 1 {
		t.Fatalf("quote did not emit one Link tag: %+v", doc["tag"])
	}

	tag, ok := tags[0].(map[string]interface{})
	if !ok || tag["type"] != "Link" || tag["href"] != quoted {
		t.Fatalf("bad Link tag: %+v", tags[0])
	}

	if tag["mediaType"] != "application/activity+json" {
		t.Fatalf("Link mediaType missing: %+v", tag)
	}

	content, ok := doc["content"].(string)
	if !ok {
		t.Fatalf("content is not a string: %T", doc["content"])
	}

	if !strings.Contains(content, `class="quote"`) || !strings.Contains(content, `href="`+quoted+`"`) {
		t.Fatalf("content did not expose the quote as a link: %q", content)
	}

	if !strings.Contains(content, "quoted this") {
		t.Fatalf("quote markup removed the note text: %q", content)
	}
}

func TestStandardObjectEmitsLinkForReplyParent(t *testing.T) {
	oldDomain := config.Domain
	config.Domain = "http://fchan.example"
	defer func() { config.Domain = oldDomain }()

	parent := "http://pleroma.example/objects/01a2b3c4"
	obj := ObjectBase{
		Type:      "Note",
		Id:        "http://fchan.example/fedi/AAA",
		Actor:     "http://fchan.example/fedi",
		Content:   "answer",
		InReplyTo: []ObjectBase{{Id: parent}},
	}

	doc := standardObject(obj)

	tags, ok := doc["tag"].([]interface{})
	if !ok || len(tags) != 1 {
		t.Fatalf("reply parent did not emit one Link tag: %+v", doc["tag"])
	}

	tag := tags[0].(map[string]interface{})
	if tag["type"] != "Link" || tag["href"] != parent {
		t.Fatalf("reply parent Link tag lost: %+v", tag)
	}
}

func TestStandardObjectPreservesExistingLink(t *testing.T) {
	oldDomain := config.Domain
	config.Domain = "http://fchan.example"
	defer func() { config.Domain = oldDomain }()

	quoted := "http://pleroma.example/objects/01a2b3c4"
	obj := ObjectBase{
		Type:  "Note",
		Id:    "http://fchan.example/fedi/AAA",
		Actor: "http://fchan.example/fedi",
		Tag: []ObjectBase{
			{Type: "Link", Href: quoted},
		},
	}

	doc := standardObject(obj)

	tags, ok := doc["tag"].([]interface{})
	if !ok || len(tags) != 1 {
		t.Fatalf("existing Link tag was not preserved exactly once: %+v", doc["tag"])
	}

	tag := tags[0].(map[string]interface{})
	if tag["type"] != "Link" || tag["href"] != quoted {
		t.Fatalf("wrong Link tag preserved: %+v", tag)
	}
}

func TestGetActorAndInstanceMitraIRIs(t *testing.T) {
	cases := []struct {
		path string
		name string
		host string
	}{
		{"https://mitra.example/actors/01HX8YKG8R", "01HX8YKG8R", "mitra.example"},
		{"https://mastodon.example/users/alice", "alice", "mastodon.example"},
		{"https://peertube.example/accounts/root", "root", "peertube.example"},
		{"https://hubzilla.example/channel/nick", "nick", "hubzilla.example"},
		{"http://localhost:3010/board-a", "board-a", "localhost:3010"},
		{"board-a@localhost:3010", "board-a", "localhost:3010"},
		{"http://iwojimagzktuisvveh6zjuv453wm6rnch6oefof66mt7nuoxn4nliwqd.onion/users/iwojima", "iwojima", "iwojimagzktuisvveh6zjuv453wm6rnch6oefof66mt7nuoxn4nliwqd.onion"},
	}

	for _, c := range cases {
		actor, instance := GetActorAndInstance(c.path)
		if actor != c.name || instance != c.host {
			t.Fatalf("GetActorAndInstance(%q) = (%q,%q), want (%q,%q)", c.path, actor, instance, c.name, c.host)
		}
	}
}

func TestDeliverSucceeded(t *testing.T) {
	cases := map[int]bool{
		200: true,
		201: true,
		202: true, // Mitra/Mastodon inbox answer
		299: true,
		100: false,
		301: false,
		401: false,
		404: false,
		500: false,
		0:   false,
	}

	for status, want := range cases {
		if got := DeliverSucceeded(status); got != want {
			t.Fatalf("DeliverSucceeded(%d) = %v, want %v", status, got, want)
		}
	}
}

func TestSignatureDateIsHTTPCanon(t *testing.T) {
	date := SignatureDate()

	if _, err := time.Parse("Mon, 02 Jan 2006 15:04:05 GMT", date); err != nil {
		t.Fatalf("SignatureDate %q is not the literal-GMT IMF-fixdate Mitra parses: %v", date, err)
	}

	if strings.HasSuffix(date, "UTC") {
		t.Fatalf("SignatureDate %q carries the UTC suffix strict verifiers reject", date)
	}
}

func TestLooksStandardActivity(t *testing.T) {
	legacy := `{"@context":"https://www.w3.org/ns/activitystreams","type":"Follow","actor":{"id":"http://x/actor/1","preferredUsername":"a"},"object":{"actor":"http://y/board"},"to":["http://y/board"]}`
	arrayCtx := `{"@context":["https://www.w3.org/ns/activitystreams","https://w3id.org/security/v1"],"type":"Follow","actor":{"id":"http://x/actor/1"},"object":"http://y/board"}`
	actorIRI := `{"@context":"https://www.w3.org/ns/activitystreams","type":"Create","actor":"http://x/users/a","object":{"type":"Note","id":"http://x/n/1"}}`

	if LooksStandardActivity([]byte(legacy)) {
		t.Fatal("legacy document misdetected as standard")
	}

	if !LooksStandardActivity([]byte(arrayCtx)) {
		t.Fatal("array @context not detected as standard")
	}

	if !LooksStandardActivity([]byte(actorIRI)) {
		t.Fatal("string actor not detected as standard")
	}
}

func TestUndoFollowInfoStandardShape(t *testing.T) {
	// Mitra/Mastodon embed the Follow with the target as a string IRI,
	// which normalization turns into {id: ...}.
	act := Activity{
		Actor: &Actor{Id: "http://mitra.example/users/i"},
		Object: ObjectBase{
			Type:  "Follow",
			Actor: "http://mitra.example/users/i",
			Object: &NestedObjectBase{
				Id: "http://fchan.example/fedi",
			},
		},
	}

	follower, target := undoFollowInfo(act)

	if follower != "http://mitra.example/users/i" || target != "http://fchan.example/fedi" {
		t.Fatalf("standard Undo not resolved: (%q,%q)", follower, target)
	}
}

func TestUndoFollowInfoLegacyWrapper(t *testing.T) {
	act := Activity{
		Actor: &Actor{Id: "http://fchan.example/actor/7"},
		Object: ObjectBase{
			Object: &NestedObjectBase{
				Type:  "Follow",
				Actor: "http://remote.example/actor/3",
				Object: &NestedObjectBase{
					Id: "http://fchan.example/board",
				},
			},
		},
	}

	follower, target := undoFollowInfo(act)

	if follower != "http://remote.example/actor/3" || target != "http://fchan.example/board" {
		t.Fatalf("legacy wrapper Undo not resolved: (%q,%q)", follower, target)
	}
}

func TestUndoFollowInfoRejectsGarbage(t *testing.T) {
	act := Activity{
		Actor:  &Actor{Id: "http://x/actor/1"},
		Object: ObjectBase{Type: "Note", Id: ""},
	}

	follower, target := undoFollowInfo(act)

	if follower != "" || target != "" {
		t.Fatalf("non-Follow Undo must resolve to nothing, got (%q,%q)", follower, target)
	}
}

func TestUndoAnnounceInfoEmbedded(t *testing.T) {
	act := Activity{
		Actor: &Actor{Id: "http://group.example/group"},
		Object: ObjectBase{
			Type:  "Announce",
			Actor: "http://group.example/group",
			Object: &NestedObjectBase{
				Id: "http://remote.example/posts/1",
			},
		},
	}

	announcer, note := undoAnnounceInfo(act)

	if announcer != "http://group.example/group" || note != "http://remote.example/posts/1" {
		t.Fatalf("embedded announce undo not resolved: (%q,%q)", announcer, note)
	}
}

func TestUndoAnnounceInfoEmbeddedCreateWrapper(t *testing.T) {
	// Some servers wrap the announced note in a Create.
	act := Activity{
		Actor: &Actor{Id: "http://group.example/group"},
		Object: ObjectBase{
			Type:  "Announce",
			Actor: "http://group.example/group",
			Object: &NestedObjectBase{
				Type: "Create",
				Object: &NestedObjectBase{
					Id: "http://remote.example/posts/2",
				},
			},
		},
	}

	announcer, note := undoAnnounceInfo(act)

	if announcer != "http://group.example/group" || note != "http://remote.example/posts/2" {
		t.Fatalf("create-wrapped announce undo not resolved: (%q,%q)", announcer, note)
	}
}

func TestUndoAnnounceInfoLegacyWrapper(t *testing.T) {
	act := Activity{
		Actor: &Actor{Id: "http://group.example/group"},
		Object: ObjectBase{
			Object: &NestedObjectBase{
				Type:  "Announce",
				Actor: "http://group.example/group",
				Object: &NestedObjectBase{
					Id: "http://remote.example/posts/3",
				},
			},
		},
	}

	announcer, note := undoAnnounceInfo(act)

	if announcer != "http://group.example/group" || note != "http://remote.example/posts/3" {
		t.Fatalf("legacy wrapper announce undo not resolved: (%q,%q)", announcer, note)
	}
}

func TestUndoAnnounceInfoIgnoresFollow(t *testing.T) {
	act := Activity{
		Actor: &Actor{Id: "http://x/users/a"},
		Object: ObjectBase{
			Type:   "Follow",
			Object: &NestedObjectBase{Id: "http://fchan.example/board"},
		},
	}

	announcer, note := undoAnnounceInfo(act)

	if announcer != "" || note != "" {
		t.Fatalf("Undo(Follow) must not resolve as an announce undo, got (%q,%q)", announcer, note)
	}
}

func TestNamesGroupFollowersCollectionAndAudience(t *testing.T) {
	group := "http://group.example/group"

	collection := Activity{
		To:     []string{group + "/followers", "https://www.w3.org/ns/activitystreams#Public"},
		Target: []string{group + "/followers"},
	}
	if !namesGroupFollowers(group, collection) {
		t.Fatal("followers collection audience not recognised")
	}

	viaAudience := Activity{
		To:       []string{"https://www.w3.org/ns/activitystreams#Public"},
		Audience: []string{group},
	}
	if !namesGroupFollowers(group, viaAudience) {
		t.Fatal("audience-named group not recognised")
	}

	direct := Activity{
		To: []string{"http://other.example/board", "https://www.w3.org/ns/activitystreams#Public"},
	}
	if namesGroupFollowers(group, direct) {
		t.Fatal("explicit member list must not be treated as a group audience")
	}
}

func TestStandardObjectStripsEmptyArtifacts(t *testing.T) {
	// Mirrors the live production note: root post whose zero-value
	// InReplyTo/Preview/Replies fields Go's encoder cannot omit.
	obj := ObjectBase{
		Type:     "Note",
		Id:       "http://fchan.example/fedi/83ST1G29",
		Name:     "тест",
		Content:  "первый пошел",
		Actor:    "http://fchan.example/fedi",
		InReplyTo: []ObjectBase{{}},
		Preview:   &NestedObjectBase{},
		Attachment: []ObjectBase{
			{
				Id:        "http://fchan.example/fedi/VHLGS1HK",
				Type:      "Attachment",
				Href:      "http://fchan.example/public/1798364281.jpg",
				MediaType: "image/jpeg",
				Name:      "jbo.jpg",
				Size:      43911,
			},
		},
	}

	act := Activity{Type: "Create", Object: obj}

	j, err := marshalActivityFor(act, true)
	if err != nil {
		t.Fatal(err)
	}

	var doc map[string]interface{}
	if err := json.Unmarshal(j, &doc); err != nil {
		t.Fatal(err)
	}

	note, ok := doc["object"].(map[string]interface{})
	if !ok {
		t.Fatalf("object missing: %s", string(j))
	}

	for _, key := range []string{"inReplyTo", "preview", "replies", "published", "updated"} {
		if _, present := note[key]; present {
			t.Fatalf("empty %q leaked into standard note: %s", key, string(j))
		}
	}

	if note["attributedTo"] != "http://fchan.example/fedi" || note["audience"] != "http://fchan.example/fedi" {
		t.Fatalf("board attribution lost: %+v", note)
	}

	att, ok := note["attachment"].([]interface{})
	if !ok || len(att) != 1 {
		t.Fatalf("attachment lost: %+v", note["attachment"])
	}

	entry := att[0].(map[string]interface{})

	if entry["type"] != "Image" {
		t.Fatalf("attachment type not standardized: %v", entry["type"])
	}

	for _, key := range []string{"replies", "preview", "inReplyTo", "published", "updated"} {
		if _, present := entry[key]; present {
			t.Fatalf("empty %q leaked into attachment: %s", key, string(j))
		}
	}
}

func TestStandardObjectKeepsRealProps(t *testing.T) {
	obj := ObjectBase{
		Type:      "Note",
		Id:        "http://fchan.example/fedi/AAA",
		Content:   "reply",
		Actor:     "http://fchan.example/fedi",
		InReplyTo: []ObjectBase{{Id: "http://fchan.example/fedi/OP"}},
		Preview:   &NestedObjectBase{Id: "http://fchan.example/public/prev.jpg"},
	}
	obj.Replies = CollectionBase{Id: "http://fchan.example/fedi/AAA/replies", TotalItems: 3}
	obj.Published = time.Now().UTC()

	act := Activity{Type: "Create", Object: obj}

	j, err := marshalActivityFor(act, true)
	if err != nil {
		t.Fatal(err)
	}

	var doc map[string]interface{}
	if err := json.Unmarshal(j, &doc); err != nil {
		t.Fatal(err)
	}

	note := doc["object"].(map[string]interface{})

	if note["inReplyTo"] != "http://fchan.example/fedi/OP" {
		t.Fatalf("inReplyTo did not collapse to a single IRI: %v", note["inReplyTo"])
	}

	preview, ok := note["preview"].(map[string]interface{})
	if !ok || preview["id"] != "http://fchan.example/public/prev.jpg" {
		t.Fatalf("real preview dropped: %s", string(j))
	}

	replies, ok := note["replies"].(map[string]interface{})
	if !ok || replies["id"] == nil {
		t.Fatalf("real replies dropped: %s", string(j))
	}

	if note["published"] == nil {
		t.Fatalf("real published dropped: %s", string(j))
	}
}

func TestStandardAttachmentCarriesUrlAndMediaType(t *testing.T) {
	obj := ObjectBase{
		Type:  "Note",
		Id:    "http://fchan.example/fedi/QP8WQSOH",
		Actor: "http://fchan.example/fedi",
		Attachment: []ObjectBase{
			{
				Type:      "Image",
				Name:      "jbo.jpg",
				Href:      "http://fchan.example/public/1798364281.jpg",
				MediaType: "image/jpeg",
			},
		},
	}

	j, err := marshalActivityFor(Activity{Type: "Create", Object: obj}, true)
	if err != nil {
		t.Fatal(err)
	}

	var doc map[string]interface{}
	if err := json.Unmarshal(j, &doc); err != nil {
		t.Fatal(err)
	}

	entries, ok := doc["object"].(map[string]interface{})["attachment"].([]interface{})
	if !ok || len(entries) != 1 {
		t.Fatalf("attachment lost: %s", string(j))
	}

	entry := entries[0].(map[string]interface{})

	// apx's MediaAttachment rejects the whole note attachment with
	// "missing field `url`" when the media IRI only sits in "href".
	if entry["url"] != "http://fchan.example/public/1798364281.jpg" {
		t.Fatalf("attachment url missing: %v", entry["url"])
	}

	if entry["mediaType"] != "image/jpeg" {
		t.Fatalf("attachment mediaType missing: %v", entry["mediaType"])
	}
}

func TestIncomingMitraAttachmentParsesToHref(t *testing.T) {
	// apx emits a single Document (not an array) whose media IRI is "url"
	// and whose MIME type is the camelCased "mediaType".
	note := `{
  "@context": ["https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1"],
  "type": "Note",
  "id": "http://127.0.0.1:3030/objects/01a2b758-5cfb-7260-87af-833e9537a353",
  "attributedTo": "http://127.0.0.1:3030/actors/mitra",
  "inReplyTo": "http://127.0.0.1:3010/fedi/QP8WQSOH",
  "content": "reply with media",
  "attachment": {
    "type": "Document",
    "mediaType": "image/jpeg",
    "name": "jbo.jpg",
    "url": "http://127.0.0.1:3030/media/272572c1-6d26-4f57-8a2b-1d75c9b99c93.jpg"
  }
}`

	obj, err := GetObjectFromJson([]byte(note))
	if err != nil {
		t.Fatal(err)
	}

	if len(obj.Attachment) != 1 {
		t.Fatalf("single attachment document did not normalize into an array: %+v", obj.Attachment)
	}

	att := obj.Attachment[0]

	if att.Href != "http://127.0.0.1:3030/media/272572c1-6d26-4f57-8a2b-1d75c9b99c93.jpg" {
		t.Fatalf("attachment url did not reach href: %+v", att)
	}

	if att.MediaType != "image/jpeg" {
		t.Fatalf("mediaType did not reach mediatype: %+v", att)
	}

	if len(att.Url) != 1 || att.Url[0].Href != att.Href {
		t.Fatalf("attachment url shape lost: %+v", att.Url)
	}

	// apx sends no "id" for media attachments; the cached media row is keyed
	// by it, so it has to be derived from the media IRI.
	if att.Id != att.Href {
		t.Fatalf("attachment id was not derived from the media url: %+v", att)
	}
}

func TestCheckValidAcceptsStandardNoteDocument(t *testing.T) {
	// The self IRI is derived from the request so the document can declare the
	// exact id the caller asked for, like Mastodon and Mitra do.
	originalAllowPrivate := config.APAllowPrivate
	config.APAllowPrivate = true
	defer func() { config.APAllowPrivate = originalAllowPrivate }()

	documents := map[string]func(iri string) string{
		"/note": func(iri string) string {
			return `{"@context":["https://www.w3.org/ns/activitystreams","https://w3id.org/security/v1"],"type":"Note","id":"` + iri + `","content":"hi"}`
		},
		"/other": func(string) string {
			return `{"@context":["https://www.w3.org/ns/activitystreams"],"type":"Note","id":"http://elsewhere.example/objects/1","content":"hi"}`
		},
		"/empty": func(iri string) string {
			return `{"@context":["https://www.w3.org/ns/activitystreams"],"type":"OrderedCollection","id":"` + iri + `","totalItems":0}`
		},
		"/legacy": func(iri string) string {
			return `{"@context":"https://www.w3.org/ns/activitystreams","type":"OrderedCollection","id":"` + iri + `","orderedItems":[{"id":"` + iri + `","type":"Note","content":"hi"}]}`
		},
		"/broken": func(string) string { return `` },
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		build, known := documents[r.URL.Path]
		if !known {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "application/activity+json")
		_, err := w.Write([]byte(build("http://" + r.Host + r.URL.Path)))

		if err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()

	for _, tc := range []struct {
		path    string
		valid   bool
		wantErr bool
		why     string
	}{
		{"/note", true, false, "standard Note declaring the fetched IRI"},
		{"/other", false, false, "document claiming a different id"},
		{"/empty", false, false, "collection without items"},
		{"/legacy", true, false, "legacy thread collection"},
		{"/broken", false, true, "unparseable body"},
	} {
		activity := Activity{Id: server.URL + tc.path}

		_, isValid, err := activity.CheckValid()
		if tc.wantErr {
			if err == nil {
				t.Fatalf("%s: expected an error", tc.why)
			}

			continue
		}

		if err != nil {
			t.Fatalf("%s: %v", tc.why, err)
		}

		if isValid != tc.valid {
			t.Fatalf("%s: expected valid=%v, got %v", tc.why, tc.valid, isValid)
		}
	}
}

func TestActorDocumentNeedsADeliveryEndpoint(t *testing.T) {
	// Mastodon and Mitra answer a post IRI with a Note that has an "id"; it is
	// not an actor, and treating it as one sent replies to <note>/inbox.
	note := Actor{Id: "http://mitra.example/objects/01a2b758", Type: "Note"}
	if note.IsActorDocument() {
		t.Fatal("a bare note document must not pass as an actor")
	}

	inboxed := Actor{Id: "http://mitra.example/users/a", Inbox: "http://mitra.example/users/a/inbox"}
	if !inboxed.IsActorDocument() {
		t.Fatal("an actor with an inbox must be accepted")
	}

	signed := Actor{Id: "http://mitra.example/users/a", PublicKey: PublicKeyPem{Id: "http://mitra.example/users/a#main-key"}}
	if !signed.IsActorDocument() {
		t.Fatal("an actor with a public key must be accepted")
	}
}

func TestIsNonActorAddressSkipsNonDeliverableAudiences(t *testing.T) {
	for _, id := range []string{
		"",
		publicAddress,
		"http://127.0.0.1:3030/actors/mitra/followers",
		"http://127.0.0.1:3030/actors/mitra/following",
		"http://127.0.0.1:3030/actors/mitra/outbox",
		"http://127.0.0.1:3030/actors/mitra/inbox",
		"not-an-iri",
	} {
		if !IsNonActorAddress(id) {
			t.Fatalf("%q must not be treated as an actor", id)
		}
	}

	for _, id := range []string{
		"http://127.0.0.1:3030/actors/mitra",
		"http://127.0.0.1:3010/fedi",
		"http://127.0.0.1:3030/objects/01a2b758-5cfb-7260-87af-833e9537a353",
	} {
		if IsNonActorAddress(id) {
			t.Fatalf("%q must stay deliverable", id)
		}
	}
}

func TestGetToFromJsonParsesObjectIRIs(t *testing.T) {
	raw := []byte(`[{"type":"Person","id":"https://example.test/a"},{"type":"Collection","href":"https://example.test/b"}]`)

	got, err := GetToFromJson(raw)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 2 || got[0] != "https://example.test/a" || got[1] != "https://example.test/b" {
		t.Fatalf("object audience not extracted: %#v", got)
	}
}

func TestGetObjectFromJsonDropsNulls(t *testing.T) {
	body := []byte(`{"@context":"https://www.w3.org/ns/activitystreams","type":"Note","id":"https://example.test/n/1","inReplyTo":null,"to":null,"tag":null}`)

	obj, err := GetObjectFromJson(body)
	if err != nil {
		t.Fatal(err)
	}

	if len(obj.InReplyTo) != 0 {
		t.Fatalf("null inReplyTo created a phantom: %#v", obj.InReplyTo)
	}

	if len(obj.To) != 0 {
		t.Fatalf("null to created a phantom: %#v", obj.To)
	}

	if len(obj.Tag) != 0 {
		t.Fatalf("null tag created a phantom: %#v", obj.Tag)
	}
}

func TestVerifyRejectsMalformedPEM(t *testing.T) {
	actor := Actor{Id: "https://example.test/actor/1"}
	actor.PublicKey.PublicKeyPem = "not a PEM"

	if err := actor.Verify("Zm9v", "base"); err == nil {
		t.Fatal("malformed PEM must fail instead of panicking")
	}
}

func TestGetActivityFromJsonRejectsInvalidInput(t *testing.T) {
	cases := map[string]string{
		"bad-context":       `{"@context":"https://example.test/wrong","type":"Follow","actor":"https://example.test/a","object":"https://example.test/b"}`,
		"missing-actor":     `{"@context":"https://www.w3.org/ns/activitystreams","type":"Follow","object":"https://example.test/b"}`,
		"null-actor":        `{"@context":"https://www.w3.org/ns/activitystreams","type":"Follow","actor":null,"object":"https://example.test/b"}`,
		"missing-object":    `{"@context":"https://www.w3.org/ns/activitystreams","type":"Follow","actor":"https://example.test/a"}`,
		"null-object":       `{"@context":"https://www.w3.org/ns/activitystreams","type":"Follow","actor":"https://example.test/a","object":null}`,
		"missing-type":      `{"@context":"https://www.w3.org/ns/activitystreams","actor":"https://example.test/a","object":"https://example.test/b"}`,
	}

	for name, body := range cases {
		app := fiber.New()

		app.Post("/", func(c *fiber.Ctx) error {
			if _, err := GetActivityFromJson(c); err == nil {
				return c.Status(500).SendString("accepted")
			}

			return c.Status(400).SendString("rejected")
		})

		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if resp.StatusCode != 400 {
			t.Fatalf("%s: invalid AP input must be rejected, got %d", name, resp.StatusCode)
		}
	}
}

func TestStandardNoteDocumentHasTopLevelContext(t *testing.T) {
	note := ObjectBase{}
	note.Type = "Note"
	note.Id = "http://localhost/fedi/Y5OQZG8Z"
	note.Actor = "http://localhost/fedi"
	note.AttributedTo = "gus"
	note.Content = "test"

	doc := StandardNoteDocument(note)

	if !contextIncludesSecurity(doc["@context"]) {
		t.Fatalf("object document must carry the security/v1 context: %+v", doc["@context"])
	}

	if doc["id"] != note.Id || doc["type"] != "Note" {
		t.Fatalf("object id/type lost: %+v", doc)
	}

	if doc["attributedTo"] != "http://localhost/fedi" {
		t.Fatalf("anonymous authorship leaked: %+v", doc)
	}

	if doc["context"] != note.Id {
		t.Fatalf("note context missing or wrong: %+v", doc["context"])
	}

	if !valueListIncludes(doc["cc"], note.Actor+"/followers") {
		t.Fatalf("note cc must include board followers: %+v", doc["cc"])
	}
}

func TestEnsureStandardNoteAudienceAddsFollowersToCc(t *testing.T) {
	note := ObjectBase{
		Id:    "http://localhost/fedi/post/1",
		Actor: "http://localhost/fedi",
		To:    []string{publicAddress},
	}

	note = ensureStandardNoteAudience(note, false)

	if !util.IsInStringArray(note.Cc, "http://localhost/fedi/followers") {
		t.Fatalf("public board notes must cc the board followers collection: %+v", note.Cc)
	}
}

func TestStandardActorDocumentHidesLegacyServiceType(t *testing.T) {
	doc := StandardActorDocument(Actor{
		Id:   "http://localhost/fedi",
		Type: "Service",
	})

	if doc["type"] != "Group" {
		t.Fatalf("legacy FChannel Service boards must federate as Group: %+v", doc["type"])
	}
}

func TestStandardActorDocumentHasContextAndGroupType(t *testing.T) {
	actor := Actor{
		Id:                "http://localhost/fedi",
		Type:              "",
		Inbox:             "http://localhost/fedi/inbox",
		Outbox:            "http://localhost/fedi/outbox",
		Followers:         "http://localhost/fedi/followers",
		PreferredUsername: "fedi",
	}
	actor.PublicKey.Id = actor.Id + "#main-key"
	actor.PublicKey.Owner = actor.Id
	actor.PublicKey.PublicKeyPem = "-----BEGIN-----"

	doc := StandardActorDocument(actor)

	if !contextIncludesSecurity(doc["@context"]) {
		t.Fatalf("actor document must carry the security/v1 context: %+v", doc["@context"])
	}

	if doc["type"] != "Group" {
		t.Fatalf("board actor type must default to Group: %+v", doc)
	}

	pub, ok := doc["publicKey"].(map[string]interface{})
	if !ok || pub["id"] != actor.PublicKey.Id {
		t.Fatalf("publicKey missing or malformed: %+v", doc["publicKey"])
	}
}

func TestStandardOutboxUsesAnnounceActivities(t *testing.T) {
	actor := Actor{
		Id:        "http://localhost/fedi",
		Type:      "Group",
		Outbox:    "http://localhost/fedi/outbox",
		Followers: "http://localhost/fedi/followers",
	}

	doc := StandardOutboxCollection(actor, []string{"http://localhost/fedi/post/1"}, 1, false)

	if doc["type"] != "OrderedCollection" || doc["id"] != actor.Outbox || doc["first"] != actor.Outbox+"?page=true" {
		t.Fatalf("outbox collection malformed: %+v", doc)
	}

	if !contextIncludesSecurity(doc["@context"]) {
		t.Fatalf("outbox must carry the security/v1 context: %+v", doc["@context"])
	}

	items, ok := doc["orderedItems"].([]interface{})
	if !ok || len(items) != 1 {
		t.Fatalf("outbox must contain one activity: %+v", doc["orderedItems"])
	}

	item, ok := items[0].(map[string]interface{})
	if !ok {
		t.Fatalf("outbox item is not an object: %+v", items[0])
	}

	if item["type"] != "Announce" {
		t.Fatalf("outbox must expose Announce activities, got %+v", item)
	}

	if item["object"] != "http://localhost/fedi/post/1" {
		t.Fatalf("announce object IRI lost: %+v", item)
	}

	if !valueListIncludes(item["target"], actor.Followers) {
		t.Fatalf("announce must target the group followers collection: %+v", item)
	}
}

func TestStandardAnnounceHasGroupTarget(t *testing.T) {
	board := Actor{
		Id:        "http://localhost:8081/actor/5",
		Followers: "http://localhost:8081/actor/5/followers",
	}

	announce := StandardAnnounce(board, "http://localhost:8081/actor/9/post/57", []string{"https://mitra.example/actors/carol"})

	out, err := marshalActivityFor(announce, true)
	if err != nil {
		t.Fatal(err)
	}

	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}

	target, ok := m["target"].([]interface{})
	if !ok || len(target) != 1 || target[0] != board.Followers {
		t.Fatalf("standard Announce must target the group followers collection: %v", m)
	}
}

func TestStandardActorDocumentAdvertisesMembers(t *testing.T) {
	actor := Actor{
		Id:        "http://localhost/fedi",
		Followers: "http://localhost/fedi/followers",
	}

	doc := StandardActorDocument(actor)

	if doc["members"] != actor.Id+"/members" {
		t.Fatalf("group actor must advertise members collection: %+v", doc)
	}

	if doc["manuallyApprovesFollowers"] != false {
		t.Fatalf("group actor must declare open follows: %+v", doc)
	}

	if !contextIncludesTerm(doc["@context"], "HasMember") {
		t.Fatalf("actor context must define HasMember: %+v", doc["@context"])
	}
}

func TestStandardActorUpdateEmbedsActorDocument(t *testing.T) {
	actor := Actor{
		Type:              "Person",
		Id:                "https://remote.example/users/alice",
		Name:              "Alice",
		PreferredUsername: "alice",
		Summary:           "updated profile",
		Inbox:             "https://remote.example/users/alice/inbox",
		Outbox:            "https://remote.example/users/alice/outbox",
		Followers:         "https://remote.example/users/alice/followers",
	}
	actor.PublicKey = PublicKeyPem{
		Id:           actor.Id + "#main-key",
		Owner:        actor.Id,
		PublicKeyPem: "-----BEGIN PUBLIC KEY-----",
	}

	act := Activity{}
	act.AtContext.Context = "https://www.w3.org/ns/activitystreams"
	act.Type = "Update"
	act.Id = "https://remote.example/activities/update/1"
	act.Actor = &actor
	act.To = []string{actor.Followers}
	act.Object = ObjectBase{Type: actor.Type, Id: actor.Id, Name: actor.Name, Summary: actor.Summary}

	out, err := marshalActivityFor(act, true)
	if err != nil {
		t.Fatal(err)
	}

	var doc map[string]interface{}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}

	if doc["actor"] != actor.Id {
		t.Fatalf("standard actor update must address the actor by IRI: %+v", doc["actor"])
	}

	obj, ok := doc["object"].(map[string]interface{})
	if !ok {
		t.Fatalf("actor Update object must be an actor document, got %T", doc["object"])
	}

	if obj["type"] != "Person" || obj["id"] != actor.Id || obj["summary"] != "updated profile" {
		t.Fatalf("actor document fields lost: %+v", obj)
	}

	if obj["preferredUsername"] != "alice" {
		t.Fatalf("preferredUsername lost: %+v", obj)
	}

	if !contextIncludesSecurity(doc["@context"]) {
		t.Fatalf("standard actor update context must include security/v1: %+v", doc["@context"])
	}

	if !LooksStandardActivity(out) {
		t.Fatal("standard actor update should be recognized as standard activity")
	}
}

func TestLegacyActorUpdateKeepsLegacyShape(t *testing.T) {
	actor := Actor{
		Type:      "Group",
		Id:        "http://localhost:8081/actor/4",
		Name:      "board",
		Summary:   "updated",
		Inbox:     "http://localhost:8081/actor/4/inbox",
		Outbox:    "http://localhost:8081/actor/4/outbox",
		Followers: "http://localhost:8081/actor/4/followers",
	}
	actor.PublicKey = PublicKeyPem{Id: actor.Id + "#main-key", Owner: actor.Id}

	act := Activity{}
	act.AtContext.Context = "https://www.w3.org/ns/activitystreams"
	act.Type = "Update"
	act.Actor = &actor
	act.To = []string{actor.Followers}
	act.Object = ObjectBase{Type: actor.Type, Id: actor.Id, Summary: actor.Summary}

	out, err := marshalActivityFor(act, false)
	if err != nil {
		t.Fatal(err)
	}

	var doc map[string]interface{}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}

	if doc["@context"] != "https://www.w3.org/ns/activitystreams" {
		t.Fatalf("legacy actor update must use a string context: %+v", doc["@context"])
	}

	if _, ok := doc["actor"].(map[string]interface{}); !ok {
		t.Fatalf("legacy actor update must embed the actor object: %+v", doc["actor"])
	}

	obj, ok := doc["object"].(map[string]interface{})
	if !ok || obj["summary"] != "updated" {
		t.Fatalf("legacy actor update lost the actor document: %+v", doc["object"])
	}

	if LooksStandardActivity(out) {
		t.Fatal("legacy actor update must not look like a standard activity")
	}
}

func TestIncomingActorUpdateRefreshesActorCache(t *testing.T) {
	key := "alice@remote.example"

	old, hadOld := ActorCache[key]
	ActorCache[key] = Actor{
		Id:                "https://remote.example/users/alice",
		Type:              "Person",
		Inbox:             "https://remote.example/users/alice/inbox",
		PublicKey:         PublicKeyPem{Id: "https://remote.example/users/alice#main-key", PublicKeyPem: "old key"},
		PreferredUsername: "alice",
		Summary:           "old summary",
	}

	defer func() {
		if hadOld {
			ActorCache[key] = old
		} else {
			delete(ActorCache, key)
		}
	}()

	body := []byte(`{
	  "@context": ["https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1"],
	  "type": "Update",
	  "id": "https://remote.example/activities/update/1",
	  "actor": "https://remote.example/users/alice",
	  "to": ["https://remote.example/users/alice/followers"],
	  "object": {
	    "@context": ["https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1"],
	    "type": "Person",
	    "id": "https://remote.example/users/alice",
	    "name": "Alice",
	    "summary": "new summary",
	    "preferredUsername": "alice",
	    "inbox": "https://remote.example/users/alice/inbox",
	    "endpoints": {"sharedInbox": "https://remote.example/inbox"}
	  }
	}`)

	activity := Activity{
		Type:   "Update",
		Actor:  &Actor{Id: "https://remote.example/users/alice"},
		Object: ObjectBase{Type: "Person", Id: "https://remote.example/users/alice"},
	}

	updated, ok := activity.ActorUpdateFromJson(body)
	if !ok {
		t.Fatal("incoming actor Update was not recognized")
	}

	if updated.Summary != "new summary" {
		t.Fatalf("updated actor summary missing: %+v", updated)
	}

	if err := activity.ProcessInboxActorUpdate(updated); err != nil {
		t.Fatal(err)
	}

	cached := ActorCache[key]

	if cached.Summary != "new summary" {
		t.Fatalf("actor cache summary was not refreshed: %+v", cached)
	}

	if cached.PublicKey.PublicKeyPem != "old key" {
		t.Fatalf("actor cache public key should survive a partial update: %+v", cached.PublicKey)
	}

	if cached.Endpoints == nil || cached.Endpoints.SharedInbox != "https://remote.example/inbox" {
		t.Fatalf("actor cache endpoints were not refreshed: %+v", cached.Endpoints)
	}
}

func TestIncomingActorUpdateRejectsForeignActor(t *testing.T) {
	body := []byte(`{
	  "@context": ["https://www.w3.org/ns/activitystreams", "https://w3id.org/security/v1"],
	  "type": "Update",
	  "id": "https://remote.example/activities/update/1",
	  "actor": "https://remote.example/users/alice",
	  "object": {
	    "type": "Person",
	    "id": "https://remote.example/users/bob",
	    "summary": "nope"
	  }
	}`)

	activity := Activity{
		Type:   "Update",
		Actor:  &Actor{Id: "https://remote.example/users/alice"},
		Object: ObjectBase{Type: "Person", Id: "https://remote.example/users/bob"},
	}

	if _, ok := activity.ActorUpdateFromJson(body); ok {
		t.Fatal("actor Update must only update the signing actor")
	}
}

func TestStandardMembersCollectionUsesHasMember(t *testing.T) {
	actor := Actor{Id: "http://localhost/fedi"}

	doc := StandardMembersCollection(actor, []string{"https://mitra.example/actors/alice"}, 1, false)

	if doc["type"] != "OrderedCollection" || doc["id"] != actor.Id+"/members" || doc["first"] != actor.Id+"/members?page=true" {
		t.Fatalf("members collection malformed: %+v", doc)
	}

	pageDoc := StandardMembersCollection(actor, []string{"https://mitra.example/actors/alice"}, 1, true)

	if pageDoc["type"] != "OrderedCollectionPage" || pageDoc["id"] != doc["first"] || pageDoc["partOf"] != doc["id"] {
		t.Fatalf("members page malformed: %+v", pageDoc)
	}

	items, ok := doc["orderedItems"].([]interface{})
	if !ok || len(items) != 1 {
		t.Fatalf("members collection must contain HasMember items: %+v", doc["orderedItems"])
	}

	item, ok := items[0].(map[string]interface{})
	if !ok {
		t.Fatalf("members item is not an object: %+v", items[0])
	}

	if item["type"] != "HasMember" {
		t.Fatalf("members item must be HasMember, got %+v", item)
	}

	if item["actor"] != "https://mitra.example/actors/alice" || item["target"] != actor.Id || item["origin"] != "https://mitra.example/" {
		t.Fatalf("HasMember fields malformed: %+v", item)
	}
}

func TestStandardSocialCollectionSupportsPageDocument(t *testing.T) {
	id := "http://localhost/fedi/followers"

	base := StandardSocialCollectionDocument(id, []string{"http://localhost/remote"}, 1, false)

	if base["type"] != "OrderedCollection" || base["id"] != id || base["first"] != id+"?page=true" {
		t.Fatalf("social collection malformed: %+v", base)
	}

	items, ok := base["orderedItems"].([]interface{})
	if !ok || len(items) != 1 || items[0] != "http://localhost/remote" {
		t.Fatalf("social collection lost follower IRI: %+v", base["orderedItems"])
	}

	page := StandardSocialCollectionDocument(id, []string{"http://localhost/remote"}, 1, true)

	if page["type"] != "OrderedCollectionPage" || page["id"] != id+"?page=true" || page["partOf"] != id {
		t.Fatalf("social collection page malformed: %+v", page)
	}
}

func TestSignedGETRequestCarriesCavageAuthorization(t *testing.T) {
	req := httptest.NewRequest("GET", "https://remote.example/actors/alice?x=1", nil)
	req.Host = "remote.example"

	signer := Actor{
		Id:        "http://localhost/fedi",
		PublicKey: PublicKeyPem{Id: "http://localhost/fedi#main-key"},
	}

	err := signAPGetRequestWith(req, signer, func(sig string) (string, error) {
		want := "(request-target): get /actors/alice?x=1\nhost: remote.example\ndate: " + req.Header.Get("Date")
		if sig != want {
			t.Fatalf("bad signing string:\n got %q\nwant %q", sig, want)
		}

		return "c2ln", nil
	})
	if err != nil {
		t.Fatal(err)
	}

	auth := req.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Signature ") {
		t.Fatalf("signed GET must use Authorization Signature scheme: %q", auth)
	}

	if !strings.Contains(auth, `keyId="http://localhost/fedi#main-key"`) || !strings.Contains(auth, `headers="(request-target) host date"`) || !strings.Contains(auth, `signature="c2ln"`) {
		t.Fatalf("signed GET Authorization malformed: %q", auth)
	}

	if req.Header.Get("Signature") == "" {
		t.Fatalf("legacy Cavage Signature header must accompany Authorization: %+v", req.Header)
	}

	if req.Header.Get("Date") == "" {
		t.Fatalf("signed GET must set Date: %+v", req.Header)
	}
}

func TestSignedGETRedirectResigns(t *testing.T) {
	var signedTargets []string

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/actors/alice", http.StatusFound)
			return
		}

		signedTargets = append(signedTargets, r.Header.Get("Signature"))
		w.Header().Set("Content-Type", "application/activity+json")
		w.WriteHeader(200)
	}))
	defer target.Close()

	req, err := http.NewRequest("GET", target.URL+"/redirect", nil)
	if err != nil {
		t.Fatal(err)
	}

	signer := Actor{
		Id:        "http://localhost/fedi",
		PublicKey: PublicKeyPem{Id: "http://localhost/fedi#main-key"},
	}

	originalAllowPrivate := config.APAllowPrivate
	config.APAllowPrivate = true
	defer func() { config.APAllowPrivate = originalAllowPrivate }()

	resp, err := doHardenedAPGet(req, func(next *http.Request) error {
		return signAPGetRequestWith(next, signer, func(sig string) (string, error) {
			if strings.Contains(sig, " /redirect ") {
				return "initial", nil
			}

			return "resigned", nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Fatalf("unexpected redirect status %d", resp.StatusCode)
	}

	if len(signedTargets) != 1 || signedTargets[0] != "keyId=\"http://localhost/fedi#main-key\",headers=\"(request-target) host date\",signature=\"resigned\"" {
		t.Fatalf("redirect request was not re-signed: %+v", signedTargets)
	}
}

func TestHardenedAPURLBlocksPrivateTargets(t *testing.T) {
	originalAllowPrivate := config.APAllowPrivate
	config.APAllowPrivate = false
	defer func() { config.APAllowPrivate = originalAllowPrivate }()

	for _, raw := range []string{
		"file:///etc/passwd",
		"http://localhost/fedi",
		"http://127.0.0.1/fedi",
		"http://10.0.0.5/fedi",
		"http://169.254.169.254/fedi",
		"http://[::1]/fedi",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}

		if err := validateOutboundAPURL(u); err == nil {
			t.Fatalf("unsafe AP URL was allowed: %s", raw)
		}
	}

	u, err := url.Parse("https://remote.example/actors/alice")
	if err != nil {
		t.Fatal(err)
	}

	if err := validateOutboundAPURL(u); err != nil {
		t.Fatalf("public AP URL blocked: %v", err)
	}
}

func TestReadHardenedAPBodyRejectsOversizedResponses(t *testing.T) {
	originalLimit := config.APMaxFetchBytes
	config.APMaxFetchBytes = 4
	defer func() { config.APMaxFetchBytes = originalLimit }()

	resp := &http.Response{Header: make(http.Header), Body: io.NopCloser(strings.NewReader("12345"))}
	if _, err := readHardenedAPBody(resp); err == nil {
		t.Fatal("oversized AP response was accepted")
	}
}

func TestVerifyFetchedAPID(t *testing.T) {
	if err := verifyFetchedAPID([]byte(`{"id":"https://remote.example/actors/alice/"}`), "http://remote.example/actors/alice"); err != nil {
		t.Fatalf("equivalent AP document id was rejected: %v", err)
	}

	if err := verifyFetchedAPID([]byte(`{"id":"http://localhost/fedi"}`), "http://127.0.0.1/fedi"); err != nil {
		t.Fatalf("loopback alias was rejected: %v", err)
	}

	if err := verifyFetchedAPID([]byte(`{"id":"http://other.example/fedi"}`), "http://remote.example/fedi"); err == nil {
		t.Fatal("mismatched AP document id was accepted")
	}
}

func TestShouldRetryDeliveryClassifiesInboxResponses(t *testing.T) {
	cases := map[int]bool{
		// transient: worth retrying
		http.StatusInternalServerError:    true,
		http.StatusBadGateway:             true,
		http.StatusServiceUnavailable:     true,
		http.StatusTooManyRequests:        true,
		http.StatusRequestTimeout:         true,
		// permanent or success: do not retry
		http.StatusOK:                  false,
		http.StatusAccepted:            false,
		http.StatusMovedPermanently:    false,
		http.StatusFound:               false,
		http.StatusBadRequest:          false,
		http.StatusForbidden:           false,
		http.StatusNotFound:            false,
		http.StatusGone:                false,
	}

	for status, want := range cases {
		if got := shouldRetryDelivery(status); got != want {
			t.Errorf("shouldRetryDelivery(%d) = %v, want %v", status, got, want)
		}
	}
}

func TestDeliveryClientDoesNotFollowRedirects(t *testing.T) {
	var inboxHits int

	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/inbox", http.StatusFound)
		case "/inbox":
			inboxHits++
			w.WriteHeader(http.StatusAccepted)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer target.Close()

	req, err := http.NewRequest("POST", target.URL+"/redirect", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}

	resp, err := deliveryClient(req).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected the 3xx to be surfaced to the caller, got %d", resp.StatusCode)
	}

	if inboxHits != 0 {
		t.Fatalf("delivery client followed a redirect and re-POSTed to the inbox (%d hits)", inboxHits)
	}
}

func contextIncludesSecurity(raw interface{}) bool {
	values, ok := raw.([]interface{})
	if !ok || len(values) < 2 {
		return false
	}

	for _, value := range values {
		if s, ok := value.(string); ok && s == "https://w3id.org/security/v1" {
			return true
		}
	}

	return false
}

func valueListIncludes(raw interface{}, want string) bool {
	switch values := raw.(type) {
	case []string:
		for _, value := range values {
			if value == want {
				return true
			}
		}
	case []interface{}:
		for _, value := range values {
			if value == want {
				return true
			}
		}
	}

	return false
}

func emptyValueList(raw interface{}) bool {
	values, ok := raw.([]interface{})
	return ok && len(values) == 0
}

func contextIncludesTerm(raw interface{}, term string) bool {
	values, ok := raw.([]interface{})
	if !ok {
		return false
	}

	for _, value := range values {
		if m, ok := value.(map[string]interface{}); ok {
			if _, has := m[term]; has {
				return true
			}
		}
	}

	return false
}

func TestStandardCreateDocumentIncludesTopLevelASContext(t *testing.T) {
	ctx := "http://localhost/fedi/thread-root"
	act := Activity{
		Type:      "Create",
		Id:        "http://localhost/fedi/activities/create/1",
		ASContext: ctx,
		Actor:     &Actor{Id: "http://localhost/fedi", Type: "Group"},
		Object: ObjectBase{
			Type:         "Note",
			Id:           "http://localhost/fedi/post/1",
			Actor:        "http://localhost/fedi",
			AttributedTo: "http://localhost/fedi",
			Context:      ctx,
		},
	}

	out, err := marshalActivityFor(act, true)
	if err != nil {
		t.Fatal(err)
	}

	var doc map[string]interface{}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}

	if doc["context"] != ctx {
		t.Fatalf("Create must carry the AS2 thread context at the top level: %+v", doc["context"])
	}

	obj, ok := doc["object"].(map[string]interface{})
	if !ok {
		t.Fatalf("Create must embed the Note object: %+v", doc["object"])
	}

	if obj["context"] != ctx {
		t.Fatalf("embedded Note context must match the Create context: %+v", obj["context"])
	}
}

func TestStandardAnnounceHasContextAndCc(t *testing.T) {
	board := Actor{
		Id:        "http://localhost:8081/actor/5",
		Followers: "http://localhost:8081/actor/5/followers",
	}
	note := "http://localhost:8081/actor/9/post/57"

	announce := StandardAnnounce(board, note, []string{"https://mitra.example/actors/carol"})

	out, err := marshalActivityFor(announce, true)
	if err != nil {
		t.Fatal(err)
	}

	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}

	if m["context"] != note {
		t.Fatalf("standard Announce must emit a context: %+v", m["context"])
	}

	if m["object"] != note {
		t.Fatalf("standard Announce object IRI lost: %+v", m["object"])
	}

	cc, ok := m["cc"]
	if !ok {
		t.Fatalf("standard Announce must emit cc even when the audience is empty: %+v", m)
	}

	if !emptyValueList(cc) {
		t.Fatalf("standard Announce cc must be an empty array when no cc audience is present: %+v", cc)
	}
}

func TestStandardOutboxAnnounceHasContextAndCc(t *testing.T) {
	actor := Actor{
		Id:        "http://localhost/fedi",
		Type:      "Group",
		Outbox:    "http://localhost/fedi/outbox",
		Followers: "http://localhost/fedi/followers",
	}
	note := "http://localhost/fedi/post/1"

	doc := StandardOutboxActivity(actor, note)

	if doc["context"] != note {
		t.Fatalf("outbox Announce must carry the AS2 context: %+v", doc)
	}

	cc, ok := doc["cc"]
	if !ok {
		t.Fatalf("outbox Announce must emit cc: %+v", doc)
	}

	if !emptyValueList(cc) {
		t.Fatalf("outbox Announce cc must be an empty array: %+v", cc)
	}
}

func TestStandardFollowAcceptRejectEmitCc(t *testing.T) {
	for _, activityType := range []string{"Follow", "Accept", "Reject"} {
		act := Activity{
			Type: activityType,
			Id:   "http://localhost/fedi/activities/" + activityType + "/1",
			Actor: &Actor{
				Id:   "http://localhost/fedi",
				Type: "Group",
			},
			To: []string{"https://remote.example/users/alice"},
		}

		out, err := marshalActivityFor(act, true)
		if err != nil {
			t.Fatal(err)
		}

		var doc map[string]interface{}
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatal(err)
		}

		cc, ok := doc["cc"]
		if !ok {
			t.Fatalf("%s must emit cc even when no cc audience is present: %+v", activityType, doc)
		}

		if !emptyValueList(cc) {
			t.Fatalf("%s cc must be an empty array: %+v", activityType, cc)
		}
	}
}

func TestStandardActorUpdateHidesLegacyServiceType(t *testing.T) {
	actor := Actor{
		Type:              "Service",
		Id:                "http://localhost/fedi",
		Name:              "legacy board",
		PreferredUsername: "legacy",
		Inbox:             "http://localhost/fedi/inbox",
		Outbox:            "http://localhost/fedi/outbox",
		Followers:         "http://localhost/fedi/followers",
		Following:         "http://localhost/fedi/following",
	}
	actor.PublicKey = PublicKeyPem{
		Id:           actor.Id + "#main-key",
		Owner:        actor.Id,
		PublicKeyPem: "-----BEGIN PUBLIC KEY-----",
	}

	act := Activity{
		Type:  "Update",
		Id:    "http://localhost/fedi/activities/update/1",
		Actor: &actor,
		Object: ObjectBase{
			Type:  actor.Type,
			Id:    actor.Id,
			Name:  actor.Name,
		},
	}

	out, err := marshalActivityFor(act, true)
	if err != nil {
		t.Fatal(err)
	}

	var doc map[string]interface{}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}

	obj, ok := doc["object"].(map[string]interface{})
	if !ok {
		t.Fatalf("actor Update object must be an actor document, got %T", doc["object"])
	}

	if obj["type"] != "Group" {
		t.Fatalf("legacy Service actor Update must federate as Group: %+v", obj)
	}
}
