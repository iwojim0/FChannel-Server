package activitypub

import (
	"encoding/json"
	"errors"
	"net/http"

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
// repost) for every local board that follows the announcing actor.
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

	for _, e := range append(append([]string{}, activity.To...), activity.Cc...) {
		board, err := GetActorFromDB(e)
		if err != nil || board.Id == "" || board.Name == "overboard" {
			continue
		}

		following, err := board.GetFollowing()
		if err != nil {
			continue
		}

		subscribed := false
		for _, f := range following {
			if f.Id == activity.Actor.Id {
				subscribed = true
				break
			}
		}

		if !subscribed {
			continue
		}

		cached := note
		cached.Actor = board.Id

		if known, _ := cached.IsCached(); known {
			continue
		}

		if _, err := cached.WriteCache(); err != nil {
			config.Log.Printf("failed to cache announced object %s: %v", cached.Id, err)
		}
	}

	return nil
}

// ProcessInboxUpdate refreshes cached objects when the originating server
// publishes an Update. Only updates whose object originates from the same
// instance as the sending actor are applied.
func (activity Activity) ProcessInboxUpdate() error {
	obj := activity.Object

	if obj.Id == "" || activity.Actor == nil || activity.Actor.Id == "" {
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
// relation between the sender and the original follow target.
func (activity Activity) ProcessInboxUndo() error {
	if activity.Actor == nil || activity.Actor.Id == "" {
		return nil
	}

	unfollower, target := undoFollowInfo(activity)

	if unfollower == "" || target == "" {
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
