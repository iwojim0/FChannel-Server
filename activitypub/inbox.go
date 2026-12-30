package activitypub

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
)

// HandleFollowConfirmation records the outcome of a Follow request that we
// sent earlier, based on a standard Accept/Reject response addressed to a
// local actor.
func (activity Activity) HandleFollowConfirmation(accepted bool) error {
	remote := ""

	if activity.Actor != nil {
		remote = activity.Actor.Id
	}

	if remote == "" || remote == config.Domain {
		return nil
	}

	local := ""

	for _, e := range append(append([]string{}, activity.To...), activity.Cc...) {
		if res, _ := GetActorFromDB(e); res.Id != "" {
			if e == config.Domain && local == "" {
				local = e
				continue
			}

			local = e
			break
		}
	}

	if local == "" {
		return nil
	}

	if accepted {
		already, err := Actor{Id: local}.IsAlreadyFollowing(remote)
		if err != nil {
			return util.MakeError(err, "HandleFollowConfirmation")
		}

		if !already {
			query := `insert into following (id, following) values ($1, $2)`
			if _, err := config.DB.Exec(query, local, remote); err != nil {
				return util.MakeError(err, "HandleFollowConfirmation")
			}
		}

		config.Log.Println("follow confirmed for " + local)
	} else {
		query := `delete from following where id=$1 and following=$2`
		if _, err := config.DB.Exec(query, local, remote); err != nil {
			return util.MakeError(err, "HandleFollowConfirmation")
		}

		config.Log.Println("follow rejected for " + local)
	}

	return nil
}

// ProcessInboxAnnounce caches a FEP-1b12 group rebroadcast (or a plain
// repost) for every local board that is a member of the announcing group.
func (activity Activity) ProcessInboxAnnounce() error {
	if activity.Actor == nil || activity.Actor.Id == "" {
		return nil
	}

	if local, _ := activity.Actor.IsLocal(); local {
		return nil
	}

	note, err := activity.resolveAnnouncedObject()
	if err != nil {
		return util.MakeError(err, "ProcessInboxAnnounce")
	}

	// The announced note carries the peer's HTML; the board stores and renders
	// plain text, so reduce it here or the markup is persisted verbatim (and
	// re-sent onward when the board relays the Announce).
	note.Content = StandardContentToText(note.Content)

	for _, board := range announceMemberBoards(activity) {
		cached := note
		cached.Actor = board

		if known, _ := cached.IsCached(); known {
			continue
		}

		if _, err := cached.WriteCache(); err != nil {
			config.Log.Printf("failed to cache announced object %s: %v", cached.Id, err)
		}
	}

	return nil
}

// announceMemberBoards resolves the local boards a rebroadcast must reach. A
// FEP-1b12 group announces to its own followers collection (named in target,
// to/cc or the audience property), never to each member, so the membership is
// read from the following table: every local actor that follows the
// announcing group is a member. The directly-named recipients are still
// honoured so plain reposts that name a board keep working.
func announceMemberBoards(activity Activity) []string {
	if activity.Actor == nil || activity.Actor.Id == "" {
		return nil
	}

	announcer := activity.Actor.Id

	seen := map[string]bool{}
	var boards []string

	add := func(id string) {
		if id == "" || seen[id] {
			return
		}

		board, err := GetActorFromDB(id)
		if err != nil || board.Id == "" || board.Name == "overboard" {
			return
		}

		if !actorFollows(board.Id, announcer) {
			return
		}

		seen[board.Id] = true
		boards = append(boards, board.Id)
	}

	audience := append(append([]string{}, activity.To...), activity.Cc...)
	audience = append(audience, activity.Target...)

	for _, e := range audience {
		add(e)
	}

	// The rebroadcast names the group's followers collection rather than the
	// members, so expand that audience to every local subscriber.
	if namesGroupFollowers(announcer, activity) {
		for _, member := range localFollowersOf(announcer) {
			add(member)
		}
	}

	return boards
}

// namesGroupFollowers reports whether the rebroadcast audience is the group's
// own followers collection (the FEP-1b12 group audience) instead of an
// explicit member list.
func namesGroupFollowers(announcer string, activity Activity) bool {
	if announcer == "" {
		return false
	}

	if util.IsInStringArray(activity.Audience, announcer) {
		return true
	}

	audience := append(append([]string{}, activity.To...), activity.Cc...)
	audience = append(audience, activity.Target...)

	groupFollowers := announcer + "/followers"

	for _, e := range audience {
		if e == groupFollowers {
			return true
		}

		if strings.HasSuffix(e, "/followers") && strings.TrimSuffix(e, "/followers") == announcer {
			return true
		}
	}

	return false
}

// actorFollows reports whether the local actor id already follows actor.
func actorFollows(id, actor string) bool {
	var existing string

	err := config.DB.QueryRow(`select following from following where id=$1 and following=$2`, id, actor).Scan(&existing)

	return err == nil
}

// localFollowersOf lists the local actors that follow the given actor; they are
// the members of a FEP-1b12 group that announced to its followers collection.
func localFollowersOf(actor string) []string {
	if actor == "" {
		return nil
	}

	rows, err := config.DB.Query(`select id from following where following=$1`, actor)
	if err != nil {
		return nil
	}

	defer rows.Close()

	var members []string

	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			continue
		}

		members = append(members, id)
	}

	return members
}

// ProcessInboxUpdate refreshes cached objects when the originating server
// publishes an Update. Only updates whose object originates from the same
// instance as the sending actor are applied.
func (activity Activity) ProcessInboxUpdate() error {
	obj := activity.Object

	if obj.Id == "" || activity.Actor == nil || activity.Actor.Id == "" {
		return nil
	}

	if isActorObjectType(obj.Type) && obj.Id == activity.Actor.Id {
		return nil
	}

	if local, _ := activity.Actor.IsLocal(); local {
		return nil
	}

	_, actorInstance := GetActorAndInstance(activity.Actor.Id)
	_, objectInstance := GetActorAndInstance(obj.Id)

	if actorInstance == "" || objectInstance == "" || actorInstance != objectInstance {
		return nil
	}

	for _, e := range append(append([]string{}, activity.To...), activity.Cc...) {
		res, err := GetActorFromDB(e)
		if err != nil || res.Id == "" {
			continue
		}

		if known, _ := obj.IsCached(); !known {
			continue
		}

		obj.Actor = e

		// A peer's Update carries HTML content; refresh the cache from the same
		// plain-text form the board stores on Create, so an update cannot smuggle
		// markup back into an already-clean cached note.
		obj.Content = StandardContentToText(obj.Content)

		if err := obj.RefreshCache(); err != nil {
			config.Log.Printf("failed to refresh cached object %s: %v", obj.Id, err)
		}

		break
	}

	return nil
}

func actorFromRawObject(raw json.RawMessage) Actor {
	if len(raw) == 0 {
		return Actor{}
	}

	var generic interface{}

	if err := json.Unmarshal(raw, &generic); err != nil {
		return Actor{}
	}

	if id, ok := generic.(string); ok {
		return Actor{Id: id}
	}

	fields, ok := generic.(map[string]interface{})

	if !ok {
		return Actor{}
	}

	var updated Actor

	decode := func(key string, target interface{}) {
		if value, ok := fields[key]; ok {
			encoded, err := json.Marshal(value)
			if err == nil {
				json.Unmarshal(encoded, target)
			}
		}
	}

	decode("type", &updated.Type)
	decode("id", &updated.Id)
	decode("inbox", &updated.Inbox)
	decode("outbox", &updated.Outbox)
	decode("following", &updated.Following)
	decode("followers", &updated.Followers)
	decode("name", &updated.Name)
	decode("preferredUsername", &updated.PreferredUsername)
	decode("summary", &updated.Summary)
	decode("restricted", &updated.Restricted)
	decode("publicKey", &updated.PublicKey)
	decode("endpoints", &updated.Endpoints)

	return updated
}

// ActorUpdateFromJson extracts the updated actor from an incoming
// Update(Actor) activity. The parsed Activity keeps only ObjectBase fields,
// while actor documents carry inbox/endpoints/publicKey data in the raw object,
// so the raw body is required for a faithful profile refresh.
func (activity Activity) ActorUpdateFromJson(body []byte) (Actor, bool) {
	if activity.Type != "Update" || activity.Actor == nil || activity.Actor.Id == "" || activity.Object.Id == "" {
		return Actor{}, false
	}

	if !isActorObjectType(activity.Object.Type) {
		return Actor{}, false
	}

	var raw ActivityRaw

	if err := json.Unmarshal(body, &raw); err != nil {
		return Actor{}, false
	}

	updated := actorFromRawObject(raw.ObjectRaw)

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

	if updated.Id != activity.Actor.Id || !isActorObjectType(updated.Type) {
		return Actor{}, false
	}

	return updated, true
}

// ProcessInboxActorUpdate refreshes the cached profile of a remote actor that
// announced an Update for itself. Local actor rows are owned by this instance
// and are never rewritten by remote profile updates.
func (activity Activity) ProcessInboxActorUpdate(updated Actor) error {
	if activity.Actor == nil || updated.Id == "" || updated.Id != activity.Actor.Id {
		return nil
	}

	if !isActorObjectType(updated.Type) {
		return nil
	}

	if config.Domain != "" && (updated.Id == config.Domain || strings.HasPrefix(updated.Id, config.Domain+"/")) {
		return nil
	}

	name, instance := GetActorAndInstance(updated.Id)

	if name == "" || instance == "" {
		return nil
	}

	key := name + "@" + instance
	merged := updated

	if existing, ok := ActorCache[key]; ok && existing.Id != "" {
		if merged.Type == "" {
			merged.Type = existing.Type
		}

		if merged.Inbox == "" {
			merged.Inbox = existing.Inbox
		}

		if merged.Outbox == "" {
			merged.Outbox = existing.Outbox
		}

		if merged.Following == "" {
			merged.Following = existing.Following
		}

		if merged.Followers == "" {
			merged.Followers = existing.Followers
		}

		if merged.Name == "" {
			merged.Name = existing.Name
		}

		if merged.PreferredUsername == "" {
			merged.PreferredUsername = existing.PreferredUsername
		}

		if merged.Summary == "" {
			merged.Summary = existing.Summary
		}

		if merged.Endpoints == nil {
			merged.Endpoints = existing.Endpoints
		} else if existing.Endpoints != nil && merged.Endpoints.SharedInbox == "" {
			merged.Endpoints.SharedInbox = existing.Endpoints.SharedInbox
		}

		if merged.PublicKey.Id == "" && merged.PublicKey.PublicKeyPem == "" {
			merged.PublicKey = existing.PublicKey
		}

		if !merged.Restricted {
			merged.Restricted = existing.Restricted
		}
	}

	if !merged.IsActorDocument() {
		return nil
	}

	ActorCache[key] = merged
	config.Log.Printf("actor update received for %s", updated.Id)

	return nil
}

// undoFollowInfo resolves the (unfollower, target) pair carried by an Undo
// in any of the shapes seen in the wild:
//   - standard embedded form: Undo{object:{type:"Follow",actor,object}};
//   - Undo{object:"<follow IRI>"} (the Follow is dereferenced);
//   - legacy wrapper form with the Follow one level deeper.
func undoFollowInfo(activity Activity) (string, string) {
	sender := ""
	if activity.Actor != nil {
		sender = activity.Actor.Id
	}

	follow := activity.Object

	if follow.Type != "Follow" && follow.Id != "" {
		// Undo{object: "<follow IRI>"} — the IRI-only form carries no
		// payload; dereference it.
		if fetched, err := FetchObject(follow.Id); err == nil && fetched.Type == "Follow" {
			follow = fetched
		}
	}

	if follow.Type == "Follow" {
		unfollower := follow.Actor
		if unfollower == "" {
			unfollower = sender
		}

		target := ""
		if follow.Object != nil {
			target = follow.Object.Id
		}

		return unfollower, target
	}

	if follow.Object != nil && follow.Object.Type == "Follow" {
		unfollower := follow.Object.Actor
		if unfollower == "" {
			unfollower = sender
		}

		target := ""
		if follow.Object.Object != nil {
			target = follow.Object.Object.Id
		}

		return unfollower, target
	}

	return "", ""
}

// ProcessInboxUndo processes Undo(Follow) by removing the follower/following
// relation, and Undo(Announce) by dropping the cached repost.
func (activity Activity) ProcessInboxUndo() error {
	if activity.Actor == nil || activity.Actor.Id == "" {
		return nil
	}

	unfollower, target := undoFollowInfo(activity)

	if unfollower == "" || target == "" {
		if announcer, noteID := undoAnnounceInfo(activity); noteID != "" {
			return activity.processUndoAnnounce(announcer, noteID)
		}

		if config.ApDebug {
			config.Log.Printf("APDEBUG undo: no follow info from %s", activity.Actor.Id)
		}

		return nil
	}

	query := `delete from follower where id=$1 and follower=$2`
	if _, err := config.DB.Exec(query, target, unfollower); err != nil {
		return util.MakeError(err, "ProcessInboxUndo")
	}

	query = `delete from following where id=$1 and following=$2`
	if _, err := config.DB.Exec(query, unfollower, target); err != nil {
		return util.MakeError(err, "ProcessInboxUndo")
	}

	config.Log.Println("undo follow: " + unfollower + " unfollowed " + target)

	return nil
}

// undoAnnounceInfo resolves the (announcer, announced note) pair carried by an
// Undo of a repost, in the shapes seen in the wild: an embedded Announce, an
// Announce referenced by IRI, and the legacy wrapper form.
func undoAnnounceInfo(activity Activity) (string, string) {
	sender := ""
	if activity.Actor != nil {
		sender = activity.Actor.Id
	}

	ann := activity.Object

	// Undo{object:"<announce IRI>"} carries no payload; dereference it.
	if ann.Type != "Announce" && ann.Id != "" {
		if fetched, err := FetchObject(ann.Id); err == nil && fetched.Type == "Announce" {
			ann = fetched
		}
	}

	if ann.Type != "Announce" && ann.Object != nil && ann.Object.Type == "Announce" {
		ann = objectFromNested(ann.Object)
	}

	if ann.Type != "Announce" {
		return "", ""
	}

	announcer := ann.Actor
	if announcer == "" {
		announcer = sender
	}

	return announcer, announcedObjectID(ann.Object)
}

// announcedObjectID returns the IRI of the object a Create/Announce wraps,
// unwrapping any further embedded activity, or the object's own IRI.
func announcedObjectID(n *NestedObjectBase) string {
	if n == nil {
		return ""
	}

	note := objectFromNested(n)

	switch note.Type {
	case "Create", "Update", "Announce":
		if note.Object != nil {
			return announcedObjectID(note.Object)
		}
	}

	return note.Id
}

// processUndoAnnounce removes the cached reposts of a note from the boards
// that could have received them from the announcing actor. The repost marker in
// replies is only dropped when no local conversation still hangs from the note,
// so an un-repost never silently deletes a live thread.
func (activity Activity) processUndoAnnounce(announcer, noteID string) error {
	if announcer == "" && activity.Actor != nil {
		announcer = activity.Actor.Id
	}

	if announcer == "" || noteID == "" {
		return nil
	}

	result, err := config.DB.Exec(`delete from cacheactivitystream where id=$1 and type='Note' and actor in (select id from following where following=$2)`, noteID, announcer)
	if err != nil {
		return util.MakeError(err, "ProcessInboxUndo")
	}

	removed, err := result.RowsAffected()
	if err != nil {
		removed = 0
	}

	if removed > 0 {
		query := `delete from replies where id=$1 and not exists (select 1 from replies where inreplyto=$1)`
		if _, err := config.DB.Exec(query, noteID); err != nil {
			return util.MakeError(err, "ProcessInboxUndo")
		}
	}

	if config.ApDebug {
		config.Log.Printf("APDEBUG undo: %s un-announced %s (removed %d repost(s))", announcer, noteID, removed)
	}

	return nil
}

// resolveAnnouncedObject extracts the note carried by an Announce activity,
// which may be an IRI, a Note, or an embedded Create wrapping the Note.
func (activity Activity) resolveAnnouncedObject() (ObjectBase, error) {
	note := activity.Object

	switch note.Type {
	case "Create", "Update", "Announce":
		if note.Object == nil {
			return ObjectBase{}, errors.New("missing announced object")
		}

		note = objectFromNested(note.Object)
	}

	if note.Id == "" {
		return ObjectBase{}, errors.New("missing announced object id")
	}

	if note.Content == "" && note.Name == "" {
		fetched, err := FetchObject(note.Id)
		if err != nil {
			return ObjectBase{}, err
		}

		if fetched.Id != "" {
			note = fetched
		}
	}

	return note, nil
}

// FetchObject dereferences an object IRI and parses the response.
func FetchObject(id string) (ObjectBase, error) {
	var nObj ObjectBase

	req, err := http.NewRequest("GET", id, nil)
	if err != nil {
		return nObj, util.MakeError(err, "FetchObject")
	}

	req.Header.Set("Accept", config.ActivityStreams)

	resp, err := DoSignedAPGet(req)
	if err != nil {
		return nObj, util.MakeError(err, "FetchObject")
	}

	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nObj, util.MakeError(errors.New("unexpected status "+resp.Status), "FetchObject")
	}

	body, err := readHardenedAPBody(resp)
	if err != nil {
		return nObj, util.MakeError(err, "FetchObject")
	}

	if err := verifyHardenedAPContentType(resp); err != nil {
		return nObj, util.MakeError(err, "FetchObject")
	}

	if err := verifyFetchedAPID(body, resp.Request.URL.String()); err != nil {
		return nObj, util.MakeError(err, "FetchObject")
	}

	// A post IRI dereferences to a thread collection on this codebase;
	// unwrap the first item so announcements cache the note itself.
	var wrapper struct {
		Type         string            `json:"type"`
		OrderedItems []json.RawMessage `json:"orderedItems"`
		Items        []json.RawMessage `json:"items"`
	}

	if err := json.Unmarshal(body, &wrapper); err == nil {
		var first json.RawMessage

		if len(wrapper.OrderedItems) > 0 {
			first = wrapper.OrderedItems[0]
		} else if len(wrapper.Items) > 0 {
			first = wrapper.Items[0]
		}

		if first != nil {
			return GetObjectFromJson(first)
		}

		if config.ApDebug {
			config.Log.Printf("APDEBUG FetchObject %s: collection without items (%s)", id, wrapper.Type)
		}

		return GetObjectFromJson(body)
	}

	return GetObjectFromJson(body)
}

func objectFromNested(n *NestedObjectBase) ObjectBase {
	var obj ObjectBase

	obj.Type = n.Type
	obj.Id = n.Id
	obj.Name = n.Name
	obj.AttributedTo = n.AttributedTo
	obj.Content = n.Content
	obj.ContentHTML = n.ContentHTML
	obj.Published = n.Published
	obj.Updated = n.Updated
	obj.InReplyTo = n.InReplyTo
	obj.Attachment = n.Attachment
	obj.Tag = n.Tag
	obj.Summary = n.Summary
	obj.Url = n.Url
	obj.Icon = n.Icon
	obj.Image = n.Image
	obj.To = n.To
	obj.Cc = n.Cc
	obj.Bto = n.Bto
	obj.Bcc = n.Bcc
	obj.MediaType = n.MediaType
	obj.Duration = n.Duration
	obj.Size = n.Size
	obj.Object = n.Object

	if n.Replies != nil {
		obj.Replies = *n.Replies
	}

	return obj
}
