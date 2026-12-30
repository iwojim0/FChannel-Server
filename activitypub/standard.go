package activitypub

import (
	"encoding/json"
	"html"
	"strings"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
)

const publicAddress = "https://www.w3.org/ns/activitystreams#Public"

func standardContext() []interface{} {
	return []interface{}{
		"https://www.w3.org/ns/activitystreams",
		"https://w3id.org/security/v1",
		map[string]interface{}{
			"actor":        "@id",
			"attributedTo": "@id",
			"audience":     "@id",
			"cc":           "@id",
			"href":         "@id",
			"object":       "@id",
			"to":           "@id",
			"url":          "@id",
			"members":      "@id",
			"origin":       "@id",
			"target":       "@id",
			"HasMember":    "http://joinmastodon.org/ns#HasMember",
			"toot":         "http://joinmastodon.org/ns#",
		},
	}
}

// IsNonActorAddress reports whether an addressing value can not own a
// followers collection: the public address, an inlined actor document, or
// one of an actor's own collection endpoints. Mastodon-style implementations
// list the public address in to/cc, and fetching #Public/followers made every
// board post emit a failing outbound request plus "failed to get collection"
// log noise.
func IsNonActorAddress(id string) bool {
	if id == "" || id == publicAddress || !strings.HasPrefix(id, "http") {
		return true
	}

	for _, suffix := range []string{"/followers", "/following", "/outbox", "/inbox"} {
		if strings.HasSuffix(id, suffix) {
			return true
		}
	}

	return false
}

// StandardNoteDocument marshals a board post as the document served at its
// object IRI. Strict implementations (Mitra/Mastodon via apx) verify that
// the document fetched from an object IRI declares that IRI as its
// top-level id and derive visibility from the object's own to/cc; the
// legacy id-less thread-collection wrapper fails their fetch verification
// as "invalid URL". Locked posts stay unlisted (no public address).
func StandardNoteDocument(obj ObjectBase) map[string]interface{} {
	locked := false

	if config.DB != nil {
		locked, _ = obj.IsLocked()
	}

	obj = ensureStandardNoteContext(obj)

	if !locked && !util.IsInStringArray(obj.To, publicAddress) {
		obj.To = append([]string{publicAddress}, obj.To...)
	}

	obj = ensureStandardNoteAudience(obj, locked)

	m := standardObject(obj)
	m["@context"] = standardContext()

	return m
}

func StandardTombstoneDocument(obj ObjectBase) map[string]interface{} {
	doc := map[string]interface{}{
		"@context": standardContext(),
		"type":     "Tombstone",
	}

	if obj.Id != "" {
		doc["id"] = obj.Id
	}

	if obj.Deleted != "" {
		doc["deleted"] = obj.Deleted
	}

	return doc
}

func StandardActorDocument(actor Actor) map[string]interface{} {
	actorType := standardActorType(actor.Type)

	doc := map[string]interface{}{
		"@context": standardContext(),
		"type":     actorType,
	}

	if actor.Id != "" {
		doc["id"] = actor.Id
	}

	if actor.Inbox != "" {
		doc["inbox"] = actor.Inbox
	}

	if actor.Outbox != "" {
		doc["outbox"] = actor.Outbox
	}

	if actor.Following != "" {
		doc["following"] = actor.Following
	}

	if actor.Followers != "" {
		doc["followers"] = actor.Followers
	}

	if actor.Id != "" {
		doc["members"] = actor.Id + "/members"
		doc["url"] = actor.Id
	}

	doc["manuallyApprovesFollowers"] = false

	if actor.Name != "" {
		doc["name"] = actor.Name
	}

	if actor.PreferredUsername != "" {
		doc["preferredUsername"] = actor.PreferredUsername
	}

	if actor.Summary != "" {
		doc["summary"] = actor.Summary
	}

	if actor.PublicKey.Id != "" {
		doc["publicKey"] = map[string]interface{}{
			"id":           actor.PublicKey.Id,
			"owner":        actor.PublicKey.Owner,
			"publicKeyPem": actor.PublicKey.PublicKeyPem,
		}
	}

	if sharedInbox := standardSharedInbox(actor); sharedInbox != "" {
		doc["endpoints"] = map[string]interface{}{
			"sharedInbox": sharedInbox,
		}
	}

	return doc
}

// standardActorType maps FChannel's legacy Service boards to the FEP-1b12
// group vocabulary used by Mastodon/Pleroma clients.
func standardActorType(actorType string) string {
	switch actorType {
	case "", "Service":
		return "Group"
	default:
		return actorType
	}
}

// standardSharedInbox advertises FChannel's instance-wide inbox for local
// actors, allowing Mastodon/Pleroma peers to deliver group followers without
// expanding every board actor's individual inbox.
func standardSharedInbox(actor Actor) string {
	if actor.Endpoints != nil && actor.Endpoints.SharedInbox != "" {
		return actor.Endpoints.SharedInbox
	}

	if config.Domain != "" && strings.HasPrefix(actor.Id, config.Domain) {
		return config.Domain + "/inbox"
	}

	return ""
}

// LooksStandardActivity reports whether a raw incoming activity document
// could only have been produced by a standard implementation: legacy FChannel
// always emits a string @context and an embedded actor object, while standard
// servers (Mastodon, Mitra, ...) emit @context arrays and/or plain actor IRIs.
func LooksStandardActivity(body []byte) bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return false
	}

	if raw, ok := fields["@context"]; ok {
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err == nil && len(arr) > 0 {
			return true
		}
	}

	if raw, ok := fields["actor"]; ok {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil && strings.HasPrefix(s, "http") {
			return true
		}
	}

	return false
}

func isActorObjectType(objectType string) bool {
	switch objectType {
	case "Application", "Group", "Organization", "Person", "Service", "OnlineAccount":
		return true
	default:
		return false
	}
}

func sanitizeActorForPublicAP(actor Actor) Actor {
	actor.AuthRequirement = nil
	return actor
}

func actorUpdateDocumentActor(activity Activity) (Actor, bool) {
	if activity.Type != "Update" || activity.Actor == nil || activity.Actor.Id == "" || activity.Object.Id != activity.Actor.Id {
		return Actor{}, false
	}

	if !isActorObjectType(activity.Object.Type) && !activity.Actor.IsActorDocument() {
		return Actor{}, false
	}

	updated := sanitizeActorForPublicAP(*activity.Actor)

	if updated.Id == "" {
		updated.Id = activity.Object.Id
	}

	if updated.Type == "" {
		updated.Type = activity.Object.Type
	}

	if updated.Name == "" {
		updated.Name = activity.Object.Name
	}

	if updated.Summary == "" {
		updated.Summary = activity.Object.Summary
	}

	if updated.Id == "" || !isActorObjectType(updated.Type) {
		return Actor{}, false
	}

	return updated, true
}

func actorUpdateDocument(activity Activity, updated Actor, standard bool) map[string]interface{} {
	doc := map[string]interface{}{
		"type": activity.Type,
	}

	if standard {
		doc["@context"] = standardContext()
	} else {
		doc["@context"] = "https://www.w3.org/ns/activitystreams"
	}

	if activity.Id != "" {
		doc["id"] = activity.Id
	}

	if !activity.Published.IsZero() {
		doc["published"] = activity.Published
	}

	if activity.Actor != nil && activity.Actor.Id != "" {
		if standard {
			doc["actor"] = activity.Actor.Id
		} else {
			doc["actor"] = StandardActorDocument(updated)
		}
	}

	if len(activity.To) > 0 {
		doc["to"] = activity.To
	}

	if len(activity.Cc) > 0 {
		doc["cc"] = activity.Cc
	}

	doc["object"] = StandardActorDocument(updated)

	return doc
}

// marshalActivityFor serializes an activity for delivery. The legacy
// representation is byte-identical to the historical FChannel format; the
// standard representation follows AS2/ActivityPub expectations (object IRI
// for Follow, embedded Follow for Accept/Reject, actor/attributedTo as IRIs).
func marshalActivityFor(activity Activity, standard bool) ([]byte, error) {
	activity = sanitizeActivityForPublicAP(activity)

	if updated, ok := actorUpdateDocumentActor(activity); ok {
		return json.MarshalIndent(actorUpdateDocument(activity, updated, standard), "", "\t")
	}

	if !standard {
		return json.MarshalIndent(activity, "", "\t")
	}

	doc := standardDocument(activity)

	return json.MarshalIndent(doc, "", "\t")
}

func standardDocument(activity Activity) map[string]interface{} {
	doc := map[string]interface{}{
		"@context": standardContext(),
		"type":     activity.Type,
	}

	if activity.Id != "" {
		doc["id"] = activity.Id
	}

	if !activity.Published.IsZero() {
		doc["published"] = activity.Published
	}

	if activity.Actor != nil && activity.Actor.Id != "" {
		doc["actor"] = activity.Actor.Id
	}

	if len(activity.To) > 0 {
		doc["to"] = activity.To
	}

	if len(activity.Cc) > 0 {
		doc["cc"] = activity.Cc
	} else {
		switch activity.Type {
		case "Announce", "Follow", "Accept", "Reject":
			doc["cc"] = []interface{}{}
		}
	}

	if len(activity.Target) > 0 {
		doc["target"] = activity.Target
	}

	if activity.Name != "" {
		doc["name"] = activity.Name
	}

	if activity.Summary != "" {
		doc["summary"] = activity.Summary
	}

	if activity.ASContext != "" {
		doc["context"] = activity.ASContext
	}

	switch activity.Type {
	case "Follow":
		if activity.Object.Actor != "" {
			doc["object"] = activity.Object.Actor
		}
	case "Accept", "Reject":
		if activity.Object.Object != nil {
			follow := map[string]interface{}{
				"type":   "Follow",
				"actor":  activity.Object.Actor,
				"object": activity.Object.Object.Actor,
			}

			if activity.Object.Object.Id != "" {
				follow["id"] = activity.Object.Object.Id
			}

			doc["object"] = follow
		} else if activity.Object.Id != "" {
			doc["object"] = activity.Object.Id
		}
	case "Announce":
		if activity.Object.Id != "" {
			doc["object"] = activity.Object.Id
		} else {
			doc["object"] = standardObject(activity.Object)
		}
	default:
		doc["object"] = standardObject(activity.Object)
	}

	return doc
}

// standardActorFollowers returns the audience collection for an actor, using
// the historical FChannel "<actor>/followers" convention when the DB row lacks
// the field.
func standardActorFollowers(actor Actor) string {
	if actor.Followers != "" {
		return actor.Followers
	}

	if actor.Id != "" {
		return actor.Id + "/followers"
	}

	return ""
}

// ensureStandardNoteContext gives notes the AS2 thread identifier expected by
// Mastodon/Pleroma importers. Unknown reply chains fall back to the note IRI;
// fetchers can still repair the thread through inReplyTo.
func ensureStandardNoteContext(obj ObjectBase) ObjectBase {
	if obj.Context != "" {
		return obj
	}

	if obj.Id == "" {
		return obj
	}

	root := obj.Id

	if config.DB != nil {
		if threadRoot := obj.GetThreadRoot(); threadRoot != "" {
			root = threadRoot
		}
	}

	obj.Context = root

	return obj
}

// ensureStandardNoteAudience publishes the board follower collection on the
// object, which Mastodon/Pleroma use as the home-timeline audience.
func ensureStandardNoteAudience(obj ObjectBase, locked bool) ObjectBase {
	if obj.Actor == "" || locked {
		return obj
	}

	followers := obj.Actor + "/followers"

	if !util.IsInStringArray(obj.Cc, followers) {
		obj.Cc = append(obj.Cc, followers)
	}

	return obj
}

// standardObject serializes an object for standard-format delivery. Anonymous
// board poster names are normalized to the board actor; real remote actors stay
// in attributedTo. Private fields (bcc/bto/alias/tripcode) are never emitted.
// The group (board) is published as the audience per FEP-1b12.
func standardObject(obj ObjectBase) map[string]interface{} {
	obj = sanitizeObjectForPublicAP(obj)
	obj.Tag = outboundStandardTags(obj)

	raw, err := json.Marshal(obj)
	if err != nil {
		return map[string]interface{}{"id": obj.Id}
	}

	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return map[string]interface{}{"id": obj.Id}
	}

	if obj.Actor != "" {
		if obj.AttributedTo == "" {
			m["attributedTo"] = obj.Actor
		}

		m["audience"] = obj.Actor
	}

	if obj.Context != "" {
		m["context"] = obj.Context
	}

	// "actor" is an activity property in AS2, not a note property. A Note
	// served at an object IRI must not carry it: FChannel readers parse that
	// document with collection-shaped structs, and apx implementations are
	// known to react badly to activity vocabulary on Note objects.
	delete(m, "actor")
	delete(m, "postername")
	delete(m, "bcc")
	delete(m, "bto")
	delete(m, "alias")
	delete(m, "tripcode")

	// Readers on Mastodon/Mitra render "content" as HTML: a plain-text board
	// post without paragraphs arrives there as one collapsed line.
	content, _ := m["content"].(string)
	if markup := StandardTextToHTML(content); markup != "" {
		m["content"] = markup
		content = markup
	}

	if quoted := standardQuoteMarkup(obj.Tag, content); quoted != "" {
		m["content"] = quoted
		content = quoted
	}

	if mention := standardMentionMarkup(obj.Tag, content); mention != "" {
		m["content"] = mention
	}

	// The imageboard "subject" line lives in ObjectBase.Name, which marshals as
	// the AS2 "name" property. snac2 hides any Note that carries a "name"
	// (it treats it as a Question poll vote), and Mastodon/Akkoma render "name"
	// as a content-warning spoiler. Neither matches a board thread subject, so
	// drop the overloaded "name" and render the subject as a visible heading at
	// the top of the body, which every reader displays.
	if subject, ok := m["name"].(string); ok && subject != "" {
		body, _ := m["content"].(string)
		m["content"] = "<p><strong>" + html.EscapeString(subject) + "</strong></p>" + body
		delete(m, "name")
	}

	stripEmptyStandardProps(m)
	standardizeTagDocuments(m)

	return m
}

// stripEmptyStandardProps removes the zero-value artifacts Go's encoder
// cannot omit for struct/slice-of-struct fields (empty inReplyTo/preview/
// replies objects without an id, "0001-01-01" timestamps). Standard
// implementations (Mitra/Mastodon, apx enums of IRI|Object) reject such
// propertyless objects with "unexpected value type". Real values, including
// id-bearing objects, are kept. Attachment entries additionally get the
// standard document type and the "url"/"mediaType" properties apx requires.
func stripEmptyStandardProps(m map[string]interface{}) {
	for key, value := range m {
		switch key {
		case "inReplyTo":
			collapseInReplyTo(m, value)
		case "preview":
			if sub, ok := value.(map[string]interface{}); ok {
				stripEmptyStandardProps(sub)

				if !hasAnyKey(sub, "id", "href", "name", "content") {
					delete(m, key)
				}
			}
		case "replies":
			if sub, ok := value.(map[string]interface{}); ok {
				stripEmptyStandardProps(sub)

				if !hasAnyKey(sub, "id", "totalItems", "items", "orderedItems") {
					delete(m, key)
				}
			}
		case "published", "updated":
			if s, ok := value.(string); ok && strings.HasPrefix(s, "0001-01-01") {
				delete(m, key)
			}
		case "attachment", "url", "tag":
			if arr, ok := value.([]interface{}); ok {
				for _, item := range arr {
					if sub, ok := item.(map[string]interface{}); ok {
						stripEmptyStandardProps(sub)

						if key == "attachment" {
							standardizeAttachment(sub)
						}
					}
				}
			}
		case "object":
			if sub, ok := value.(map[string]interface{}); ok {
				stripEmptyStandardProps(sub)

				if !hasAnyKey(sub, "id", "type", "content", "href", "name") {
					delete(m, key)
				}
			}
		}
	}
}

// collapseInReplyTo reduces inReplyTo to a single IRI string: apx-based
// implementations (Mitra, Mastodon) type it as one IRI-or-object and reject
// an array — or an id-less object — with "unexpected value type".
func collapseInReplyTo(m map[string]interface{}, value interface{}) {
	var first string

	switch v := value.(type) {
	case string:
		first = v
	case []interface{}:
		for _, item := range v {
			switch t := item.(type) {
			case string:
				if t != "" {
					first = t
				}
			case map[string]interface{}:
				stripEmptyStandardProps(t)

				if id, ok := t["id"].(string); ok && id != "" {
					first = id
				}
			}

			if first != "" {
				break
			}
		}
	case map[string]interface{}:
		stripEmptyStandardProps(v)

		if id, ok := v["id"].(string); ok {
			first = id
		}
	}

	if first == "" {
		delete(m, "inReplyTo")
	} else {
		m["inReplyTo"] = first
	}
}

func standardizeAttachment(m map[string]interface{}) {
	mediatype, _ := m["mediatype"].(string)
	current, _ := m["type"].(string)

	if current == "" || current == "Attachment" {
		switch {
		case strings.HasPrefix(mediatype, "image/"):
			m["type"] = "Image"
		case strings.HasPrefix(mediatype, "video/"):
			m["type"] = "Video"
		case strings.HasPrefix(mediatype, "audio/"):
			m["type"] = "Audio"
		default:
			m["type"] = "Document"
		}
	}

	// apx's media attachment type requires a "url" property and reads the MIME
	// type as "mediaType"; FChannel stores both in its legacy lowercase
	// properties, so an attachment carrying only "href" is rejected by
	// Mitra/Mastodon as "missing field `url`" and the picture never arrives.
	if href, ok := m["href"].(string); ok && href != "" {
		if url, has := m["url"].(string); !has || url == "" {
			m["url"] = href
		}
	}

	if mediatype != "" {
		if mt, has := m["mediaType"].(string); !has || mt == "" {
			m["mediaType"] = mediatype
		}
	}
}

func hasAnyKey(m map[string]interface{}, keys ...string) bool {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, isStr := v.(string); isStr && s == "" {
				continue
			}

			return true
		}
	}

	return false
}

func sanitizeObjectForPublicAP(obj ObjectBase) ObjectBase {
	obj.Alias = ""
	obj.TripCode = ""
	obj.Bcc = nil
	obj.Bto = nil
	obj.ContentHTML = ""

	if obj.AttributedTo != "" && !isIRI(obj.AttributedTo) {
		if obj.Actor != "" {
			obj.AttributedTo = obj.Actor
		} else {
			obj.AttributedTo = ""
		}
	}

	obj.Replies = sanitizeCollectionBase(obj.Replies)
	obj.Attachment = sanitizeObjectSlice(obj.Attachment)
	obj.Tag = sanitizeObjectSlice(obj.Tag)
	obj.Url = sanitizeObjectSlice(obj.Url)

	return obj
}

func sanitizeCollectionBase(coll CollectionBase) CollectionBase {
	coll.Actor = Actor{Id: coll.Actor.Id, Type: coll.Actor.Type}
	coll.OrderedItems = sanitizeObjectSlice(coll.OrderedItems)
	coll.Items = sanitizeObjectSlice(coll.Items)
	return coll
}

func sanitizeObjectSlice(items []ObjectBase) []ObjectBase {
	if items == nil {
		return nil
	}

	out := make([]ObjectBase, 0, len(items))
	for _, item := range items {
		out = append(out, sanitizeObjectForPublicAP(item))
	}

	return out
}

func sanitizeActivityForPublicAP(activity Activity) Activity {
	activity.Bto = nil
	activity.Object = sanitizeObjectForPublicAP(activity.Object)
	return activity
}

func isIRI(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

// StandardAnnounce builds a FEP-1b12 group rebroadcast (Announce) for the
// given note. For delivery the recipients are expanded explicitly, while the
// activity also names the group followers collection and #Public so standard
// group clients recognize it as a community rebroadcast.
func StandardAnnounce(actor Actor, noteID string, recipients []string) Activity {
	var announce Activity

	announce.AtContext.Context = "https://www.w3.org/ns/activitystreams"
	announce.Type = "Announce"
	announce.Id = RandomActivityID(actor.Id)

	nActor := actor
	announce.Actor = &nActor

	note := ObjectBase{}
	note.Type = ""
	note.Id = noteID
	announce.Object = note
	announce.ASContext = standardAnnounceContext(noteID)
	announce.Cc = []string{}

	to := []string{}
	if actor.Followers != "" {
		to = append(to, actor.Followers)
	}
	to = append(to, publicAddress)
	to = append(to, recipients...)

	announce.To = to

	if actor.Followers != "" {
		announce.Target = []string{actor.Followers}
	}

	return announce
}

// standardAnnounceContext gives Announce the same AS2 thread root that Akkoma
// copies from the announced object. The IRI fallback is intentional: remote note
// contexts are repaired by fetching the object, while local cached posts keep
// the thread topology they were stored with.
func standardAnnounceContext(noteID string) string {
	if noteID == "" {
		return ""
	}

	if config.DB != nil {
		note := ObjectBase{Id: noteID}
		if root := note.GetThreadRoot(); root != "" {
			return root
		}
	}

	return noteID
}

func StandardOutboxActivity(actor Actor, noteID string) map[string]interface{} {
	activity := StandardAnnounce(actor, noteID, nil)

	doc := map[string]interface{}{
		"@context": standardContext(),
		"id":       activity.Id,
		"type":     "Announce",
		"actor":    actor.Id,
		"object":   noteID,
	}

	if activity.ASContext != "" {
		doc["context"] = activity.ASContext
	}

	if len(activity.To) > 0 {
		doc["to"] = activity.To
	}

	if len(activity.Cc) > 0 {
		doc["cc"] = activity.Cc
	} else {
		doc["cc"] = []interface{}{}
	}

	if len(activity.Target) > 0 {
		doc["target"] = activity.Target
	}

	if actor.Id != "" {
		doc["audience"] = actor.Id
	}

	return doc
}

func StandardOutboxCollection(actor Actor, noteIDs []string, total int, page bool) map[string]interface{} {
	items := make([]interface{}, 0, len(noteIDs))

	for _, id := range noteIDs {
		if id == "" {
			continue
		}

		items = append(items, StandardOutboxActivity(actor, id))
	}

	return StandardCollectionDocument(actor.Outbox, items, total, page)
}

func StandardMembersCollection(actor Actor, memberIDs []string, total int, page bool) map[string]interface{} {
	collectionID := actor.Id + "/members"
	items := make([]interface{}, 0, len(memberIDs))

	for _, id := range memberIDs {
		if id == "" {
			continue
		}

		item := map[string]interface{}{
			"@context": standardContext(),
			"type":     "HasMember",
			"actor":    id,
		}

		if origin := originFromIRI(id); origin != "" {
			item["origin"] = origin
		}

		if actor.Id != "" {
			item["target"] = actor.Id
		}

		items = append(items, item)
	}

	return StandardCollectionDocument(collectionID, items, total, page)
}

func StandardSocialCollectionDocument(collectionID string, memberIDs []string, total int, page bool) map[string]interface{} {
	items := make([]interface{}, 0, len(memberIDs))

	for _, id := range memberIDs {
		if id == "" {
			continue
		}

		items = append(items, id)
	}

	return StandardCollectionDocument(collectionID, items, total, page)
}

func StandardCollectionDocument(collectionID string, items []interface{}, total int, page bool) map[string]interface{} {
	first := collectionID + "?page=true"

	doc := map[string]interface{}{
		"@context":     standardContext(),
		"type":         "OrderedCollection",
		"id":           collectionID,
		"totalItems":   total,
		"orderedItems": items,
		"first":        first,
	}

	if page {
		doc["type"] = "OrderedCollectionPage"
		doc["id"] = first
		doc["partOf"] = collectionID
	}

	return doc
}

func originFromIRI(id string) string {
	i := strings.Index(id, "://")
	if i < 0 {
		return ""
	}

	rest := id[i+len("://"):]

	if slash := strings.Index(rest, "/"); slash >= 0 {
		return id[:i+len("://")+slash+1]
	}

	return id + "/"
}

// outboundStandardTags keeps existing Link/Mention tags and adds the outbound
// side of the Mastodon/Mitra mention and quote contract:
//   - tag.type == "Mention" with tag.href == actor IRI;
//   - tag.type == "Link" with tag.href == quoted object IRI (FEP-e232).
//
// Privacy-sensitive board authorship stays hidden behind the board; quote links
// are only promoted from IRIs that are already visible in the post.
func outboundStandardTags(obj ObjectBase) []ObjectBase {
	var tags []ObjectBase
	seenMentions := make(map[string]bool)
	seenLinks := make(map[string]bool)

	addExisting := func(tag ObjectBase) {
		if tag.Href == "" {
			return
		}

		switch tag.Type {
		case "Mention":
			if seenMentions[tag.Href] {
				return
			}

			tags = append(tags, tag)
			seenMentions[tag.Href] = true
		case "Link":
			if seenLinks[tag.Href] {
				return
			}

			tags = append(tags, tag)
			seenLinks[tag.Href] = true
		}
	}

	addMention := func(actorID string) {
		if !mentionableActorID(actorID) || seenMentions[actorID] {
			return
		}

		tags = append(tags, MentionTag(actorID))
		seenMentions[actorID] = true
	}

	addLink := func(id string) {
		id = cleanQuoteIRI(id)

		if !linkableQuoteIRI(id) || seenLinks[id] {
			return
		}

		tags = append(tags, ObjectBase{Type: "Link", Href: id})
		seenLinks[id] = true
	}

	for _, tag := range obj.Tag {
		addExisting(tag)
	}

	for _, id := range obj.To {
		addMention(id)
	}

	for _, id := range obj.Cc {
		addMention(id)
	}

	for _, parent := range obj.InReplyTo {
		addLink(parent.Id)

		if parent.Id != "" && config.DB != nil {
			if author, err := cachedAuthor(parent.Id); err == nil {
				addMention(author)
			}
		}
	}

	for _, match := range quoteRef.FindAllStringSubmatch(obj.Content, -1) {
		if len(match) > 1 {
			addLink(match[1])
		}
	}

	return tags
}

// linkableQuoteIRI accepts the IRI shapes FChannel quotes with ">>": ordinary
// AP object URLs. Actor paths, collection endpoints and non-http schemes stay
// out of Link tags because mentions already carry actor references.
func linkableQuoteIRI(id string) bool {
	if id == "" || !strings.HasPrefix(id, "http") || id == publicAddress {
		return false
	}

	if !crossLink.MatchString(id) {
		return false
	}

	for _, marker := range []string{"/users/", "/actors/", "/accounts/", "/channel/", "/profile/", "/inbox/", "/outbox/", "/followers/", "/following/", "/context/", "/activities/"} {
		if strings.Contains(id, marker) {
			return false
		}
	}

	return true
}

func cleanQuoteIRI(id string) string {
	return strings.TrimRight(id, ".,;:!?)]}\"'")
}

func standardQuoteMarkup(tags []ObjectBase, content string) string {
	if len(tags) == 0 || content == "" {
		return ""
	}

	changed := false

	for _, tag := range tags {
		if tag.Type != "Link" || tag.Href == "" {
			continue
		}

		quoted := ">>" + tag.Href

		if !strings.Contains(content, quoted) {
			continue
		}

		link := `<a class="quote" href="` + html.EscapeString(tag.Href) + `" rel="noopener">&gt;&gt;` + html.EscapeString(tag.Href) + `</a>`
		content = strings.ReplaceAll(content, quoted, link)
		changed = true
	}

	if !changed {
		return ""
	}

	return content
}

func standardizeTagDocuments(m map[string]interface{}) {
	tags, ok := m["tag"]
	if !ok {
		return
	}

	switch tv := tags.(type) {
	case map[string]interface{}:
		standardizeTagDocument(tv)
	case []interface{}:
		for _, item := range tv {
			if tag, ok := item.(map[string]interface{}); ok {
				standardizeTagDocument(tag)
			}
		}
	}
}

func standardizeTagDocument(tag map[string]interface{}) {
	typ, _ := tag["type"].(string)
	if typ != "Link" {
		return
	}

	delete(tag, "mediatype")

	if _, ok := tag["mediaType"]; !ok {
		tag["mediaType"] = "application/activity+json"
	}
}

// mentionableActorID rejects the addressing values that are not actors: the
// public address, local boards, collection endpoints, and ordinary post IRIs
// which must never be promoted to a Mention tag.
func mentionableActorID(id string) bool {
	if id == "" || !strings.HasPrefix(id, "http") {
		return false
	}

	if IsNonActorAddress(id) {
		return false
	}

	if isLocalAPActor(id) {
		return false
	}

	for _, marker := range []string{"/objects/", "/posts/", "/notes/", "/activities/", "/context/", "/status/", "/statuses/", "/inbox/", "/outbox/", "/followers/", "/following/"} {
		if strings.Contains(id, marker) {
			return false
		}
	}

	return true
}

func isLocalAPActor(id string) bool {
	if id == "" || config.Domain == "" {
		return false
	}

	if id == config.Domain || strings.HasPrefix(id, config.Domain+"/") {
		return true
	}

	_, instance := GetActorAndInstance(id)

	return instance != "" && isLocalInstance(instance)
}

// standardMentionMarkup adds visible AS2 mention markup to the HTML content
// that standard readers receive. The board's stored plain text is unchanged;
// this only affects the outbound standard representation.
func standardMentionMarkup(tags []ObjectBase, content string) string {
	if len(tags) == 0 {
		return ""
	}

	var marks []string

	for _, tag := range tags {
		if tag.Type != "Mention" || tag.Href == "" {
			continue
		}

		label := tag.Name
		if label == "" {
			label = tag.Href
		}

		if strings.Contains(content, tag.Href) || (strings.HasPrefix(label, "@") && strings.Contains(content, label)) {
			continue
		}

		marks = append(marks, `<span class="h-card"><a class="u-url mention" href="`+html.EscapeString(tag.Href)+`" rel="noopener">`+html.EscapeString(label)+`</a></span>`)
	}

	if len(marks) == 0 {
		return ""
	}

	return "<p>" + strings.Join(marks, " ") + "</p>" + content
}
