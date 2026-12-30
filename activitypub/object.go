package activitypub

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"fmt"
	"net/smtp"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
)

func (obj ObjectBase) WantToCache(actor Actor) (bool, error) {
	// Standard notes carry no "actor" property; the author sits in
	// attributedTo.
	poster := obj.Actor
	if poster == "" {
		poster = obj.AttributedTo
	}

	reqActivity := Activity{Id: poster + "/followers"}
	objFollowers, err := reqActivity.GetCollection()

	if err != nil {
		return false, util.MakeError(err, "WantToCache")
	}

	actorFollowing, err := actor.GetFollowing()

	if err != nil {
		return false, util.MakeError(err, "WantToCache")
	}

	isOP, _ := obj.CheckIfOP()

	entries := objFollowers.Entries()

	if config.ApDebug {
		config.Log.Printf("APDEBUG wantToCache: poster %s, actor %s, %d follower entries", poster, actor.Id, len(entries))
	}

	for _, e := range entries {
		if e.Id == actor.Id {
			return true, nil
		}

		for _, k := range actorFollowing {
			if e.Id == k.Id && !isOP && len(obj.InReplyTo) > 0 && obj.InReplyTo[0].Id != "" {
				return true, nil
			}
		}
	}

	return false, nil
}

func (obj ObjectBase) CreateActivity(activityType string) (Activity, error) {
	var newActivity Activity

	actor, err := FingerActor(obj.Actor)
	if err != nil {
		return newActivity, util.MakeError(err, "CreateActivity")
	}

	obj = ensureStandardNoteContext(obj)

	newActivity.AtContext.Context = "https://www.w3.org/ns/activitystreams"
	newActivity.Type = activityType
	newActivity.Id = RandomActivityID(obj.Actor)
	newActivity.ASContext = obj.Context
	newActivity.Published = obj.Published
	newActivity.Actor = &actor
	newActivity.Object = obj

	for _, e := range obj.To {
		if obj.Actor != e {
			newActivity.To = append(newActivity.To, e)
		}
	}

	for _, e := range obj.Cc {
		if obj.Actor != e {
			newActivity.Cc = append(newActivity.Cc, e)
		}
	}

	// Strict servers (Mitra/Mastodon) resolve post visibility from the
	// embedded object's own to/cc: a Create whose Note omits the public
	// address lands as a private conversation there. Public posts must
	// carry #Public on the object itself; locked posts stay unlisted.
	if activityType == "Create" {
		if locked, _ := obj.IsLocked(); !locked {
			if !util.IsInStringArray(newActivity.Object.To, publicAddress) {
				newActivity.Object.To = append([]string{publicAddress}, newActivity.Object.To...)
			}

			if !util.IsInStringArray(newActivity.To, publicAddress) {
				newActivity.To = append([]string{publicAddress}, newActivity.To...)
			}

			if followers := standardActorFollowers(actor); followers != "" {
				if !util.IsInStringArray(newActivity.Object.Cc, followers) {
					newActivity.Object.Cc = append(newActivity.Object.Cc, followers)
				}

				if !util.IsInStringArray(newActivity.Cc, followers) {
					newActivity.Cc = append(newActivity.Cc, followers)
				}
			}
		}
	}

	return newActivity, nil
}

func (obj ObjectBase) CheckIfOP() (bool, error) {
	var id string

	query := `select id from replies where inreplyto='' and id=$1 `
	if err := config.DB.QueryRow(query, obj.Id).Scan(&id); err != nil {
		return false, nil
	}

	return true, nil
}

func (obj ObjectBase) GetOP() (string, error) {
	var id string

	query := `select id from replies where inreplyto='' and id in (select inreplyto from replies where id=$1)`

	if err := config.DB.QueryRow(query, obj.Id).Scan(&id); err != nil {
		return obj.Id, nil
	}

	return id, nil
}

// GetThreadRoot walks the replies chain up to the top-level post of the thread
// that contains obj.Id, however deep the reply nests (GetOP only climbs a
// single level). Standard peers set inReplyTo to the exact note they answer,
// often a mid-thread reply, while the board groups every reply flat against the
// thread OP. Returns "" when obj.Id is not part of a known local thread, so the
// caller can leave an unknown parent untouched.
func (obj ObjectBase) GetThreadRoot() string {
	var root string

	query := `with recursive anc(x) as (
		select cast($1 as text)
		union
		select r.inreplyto::text from replies r join anc a on r.id = a.x and a.x <> ''
	)
	select r.id from replies r join anc a on r.id = a.x where r.inreplyto = '' limit 1`

	if err := config.DB.QueryRow(query, obj.Id).Scan(&root); err != nil {
		return ""
	}

	return root
}

// IsOffBoardInteraction reports whether obj is an answer to a note the server
// does not know as part of any local thread. Such activities are mentions of a
// board, not board-authored posts, so they must be cached but not relayed to
// the receiving board's followers.
func IsOffBoardInteraction(obj ObjectBase) bool {
	if len(obj.InReplyTo) == 0 || obj.InReplyTo[0].Id == "" {
		return false
	}

	return (ObjectBase{Id: obj.InReplyTo[0].Id}).GetThreadRoot() == ""
}

func (obj ObjectBase) CreatePreview() *NestedObjectBase {
	var nPreview NestedObjectBase

	re := regexp.MustCompile(`/.+$`)
	mimetype := re.ReplaceAllString(obj.MediaType, "")

	if mimetype != "image" {
		return &nPreview
	}

	re = regexp.MustCompile(`.+/`)
	file := re.ReplaceAllString(obj.MediaType, "")
	href := util.GetUniqueFilename(file)

	nPreview.Type = "Preview"
	nPreview.Name = obj.Name
	nPreview.Href = config.Domain + "" + href
	nPreview.MediaType = obj.MediaType
	nPreview.Size = obj.Size
	nPreview.Published = obj.Published

	re = regexp.MustCompile(`/public/.+`)
	objFile := re.FindString(obj.Href)

	var cmd *exec.Cmd
	switch obj.MediaType {
	case "image/gif": 
		cmd = exec.Command("convert", "."+objFile, "-coalesce", "-scale", "250x250>", "+dither", "-remap", "."+objFile+"[0]", "-layers", "Optimize", "-strip", "."+href)
	default:
		cmd = exec.Command("convert", "."+objFile, "-resize", "250x250>", "-strip", "."+href)
	}

	if err := cmd.Run(); err != nil {
		// TODO: previously we would call CheckError here
		var preview NestedObjectBase
		return &preview
	}

	return &nPreview
}

func (obj ObjectBase) DeleteAndRepliesRequest() error {
	nObj, err := obj.GetCollectionFromPath()
	if err != nil {
		return util.MakeError(err, "DeleteAndRepliesRequest")
	}

	if obj.Actor == "" && len(nObj.OrderedItems) > 0 {
		obj.Actor = nObj.OrderedItems[0].Actor
	}

	activity, err := obj.CreateActivity("Delete")

	if err != nil {
		return util.MakeError(err, "DeleteAndRepliesRequest")
	}

	activity.Actor.Id = nObj.OrderedItems[0].Actor
	activity.Object = nObj.OrderedItems[0]
	objActor, _ := GetActor(nObj.OrderedItems[0].Actor)
	followers, err := objActor.GetFollower()

	if err != nil {
		return util.MakeError(err, "DeleteAndRepliesRequest")
	}
	for _, e := range followers {
		activity.To = append(activity.To, e.Id)
	}

	following, err := objActor.GetFollowing()
	if err != nil {
		return util.MakeError(err, "DeleteAndRepliesRequest")
	}

	for _, e := range following {
		activity.To = append(activity.To, e.Id)
	}

	err = activity.MakeRequestInbox()

	return util.MakeError(err, "DeleteAndRepliesRequest")
}

// TODO break this off into seperate for Cache
func (obj ObjectBase) DeleteAttachment() error {
	query := `delete from activitystream where id in (select attachment from activitystream where id=$1)`
	if _, err := config.DB.Exec(query, obj.Id); err != nil {
		return util.MakeError(err, "DeleteAttachment")
	}

	query = `delete from cacheactivitystream where id in (select attachment from cacheactivitystream where id=$1)`
	_, err := config.DB.Exec(query, obj.Id)
	return util.MakeError(err, "DeleteAttachment")
}

func (obj ObjectBase) DeleteAttachmentFromFile() error {
	var href string

	query := `select href from activitystream where id in (select attachment from activitystream where id=$1)`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&href); err != nil {
		return nil
	}

	href = strings.Replace(href, config.Domain+"/", "", 1)
	if href != "static/notfound.png" {
		if _, err := os.Stat(href); err != nil {
			return nil
		}
		return os.Remove(href)
	}

	return nil
}

// TODO break this off into seperate for Cache
func (obj ObjectBase) DeletePreview() error {
	query := `delete from activitystream where id=$1`

	if _, err := config.DB.Exec(query, obj.Id); err != nil {
		return util.MakeError(err, "DeletePreview")
	}

	query = `delete from cacheactivitystream where id in (select preview from cacheactivitystream where id=$1)`

	_, err := config.DB.Exec(query, obj.Id)
	return util.MakeError(err, "")
}

func (obj ObjectBase) DeletePreviewFromFile() error {
	var href string

	query := `select href from activitystream where id in (select preview from activitystream where id=$1)`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&href); err != nil {
		return nil
	}

	href = strings.Replace(href, config.Domain+"/", "", 1)
	if href != "static/notfound.png" {
		if _, err := os.Stat(href); err != nil {
			return nil
		}
		return os.Remove(href)
	}

	return nil
}

func (obj ObjectBase) DeleteAll() error {
	if err := obj.DeleteReported(); err != nil {
		return util.MakeError(err, "DeleteAll")
	}

	if err := obj.DeleteAttachmentFromFile(); err != nil {
		return util.MakeError(err, "DeleteAll")
	}

	if err := obj.DeleteAttachment(); err != nil {
		return util.MakeError(err, "DeleteAll")
	}

	if err := obj.DeletePreviewFromFile(); err != nil {
		return util.MakeError(err, "DeleteAll")
	}

	if err := obj.DeletePreview(); err != nil {
		return util.MakeError(err, "DeleteAll")
	}

	if err := obj.Delete(); err != nil {
		return util.MakeError(err, "DeleteAll")
	}

	return obj.DeleteRepliedTo()
}

// TODO break this off into seperate for Cache
func (obj ObjectBase) Delete() error {
	query := `delete from activitystream where id=$1`
	if _, err := config.DB.Exec(query, obj.Id); err != nil {
		return util.MakeError(err, "Delete")
	}

	query = `delete from cacheactivitystream where id=$1`
	_, err := config.DB.Exec(query, obj.Id)
	return util.MakeError(err, "Delete")
}

func (obj ObjectBase) DeleteInReplyTo() error {
	query := `delete from replies where id in (select id from replies where inreplyto=$1)`
	_, err := config.DB.Exec(query, obj.Id)
	return util.MakeError(err, "DeleteInReplyTo")
}

func (obj ObjectBase) DeleteRepliedTo() error {
	query := `delete from replies where id=$1`
	_, err := config.DB.Exec(query, obj.Id)
	return util.MakeError(err, "DeleteRepliedTo")
}

func (obj ObjectBase) DeleteRequest() error {
	nObj, err := obj.GetFromPath()

	if err != nil {
		return util.MakeError(err, "DeleteRequest")
	}

	// Resolve the actor before building the activity so its id is rooted at an
	// absolute actor URI. The password-delete flow passes ObjectBase{Id} with no
	// actor, which previously produced a relative "/activity/..." id.
	if obj.Actor == "" {
		obj.Actor = nObj.Actor
	}

	activity, err := obj.CreateActivity("Delete")

	if err != nil {
		return util.MakeError(err, "DeleteRequest")
	}

	actor, err := FingerActor(nObj.Actor)

	if err != nil {
		return util.MakeError(err, "DeleteRequest")
	}

	activity.Actor = &actor
	objActor, _ := GetActor(nObj.Actor)
	followers, err := objActor.GetFollower()

	if err != nil {
		return util.MakeError(err, "DeleteRequest")
	}

	for _, e := range followers {
		activity.To = append(activity.To, e.Id)
	}

	following, err := objActor.GetFollowing()
	if err != nil {
		return util.MakeError(err, "DeleteRequest")
	}

	for _, e := range following {
		activity.To = append(activity.To, e.Id)
	}

	err = activity.MakeRequestInbox()

	return util.MakeError(err, "DeleteRequest")
}

func (obj ObjectBase) DeleteReported() error {
	query := `delete from reported where id=$1`
	_, err := config.DB.Exec(query, obj.Id)

	return util.MakeError(err, "DeleteReported")
}

func (obj ObjectBase) GetCollectionLocal() (Collection, error) {
	var nColl Collection
	var result []ObjectBase

	var rows *sql.Rows
	var err error

	query := `select x.id, x.name, x.alias, x.content, x.type, x.published, x.updated, x.attributedto, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive from (select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where id=$1 and (type='Note' or type='Archive') union select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where id=$1 and (type='Note' or type='Archive')) as x`
	if rows, err = config.DB.Query(query, obj.Id); err != nil {
		return nColl, util.MakeError(err, "GetCollectionLocal")
	}

	defer rows.Close()
	for rows.Next() {
		var actor Actor
		var post ObjectBase

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		err = rows.Scan(&post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.Updated, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive)

		if err != nil {
			return nColl, util.MakeError(err, "GetCollectionLocal")
		}

		post.Sticky, _ = post.IsSticky()
		post.Locked, _ = post.IsLocked()

		post.Actor = actor.Id

		if post.InReplyTo, err = post.GetInReplyTo(); err != nil {
			return nColl, util.MakeError(err, "GetCollectionLocal")
		}

		var postCnt int
		var imgCnt int

		if post.Replies, postCnt, imgCnt, err = post.GetReplies(); err != nil {
			return nColl, util.MakeError(err, "GetCollectionLocal")
		}

		if post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetRepliesCount(); err != nil {
			return nColl, util.MakeError(err, "GetCollectionLocal")
		}

		post.Replies.TotalItems = post.Replies.TotalItems + postCnt
		post.Replies.TotalImgs = post.Replies.TotalImgs + imgCnt

		if post.Attachment, err = post.Attachment[0].GetAttachment(); err != nil {
			return nColl, util.MakeError(err, "GetCollectionLocal")
		}

		if post.Preview, err = post.Preview.GetPreview(); err != nil {
			return nColl, util.MakeError(err, "GetCollectionLocal")
		}

		result = append(result, post)
	}

	nColl.AtContext.Context = "https://www.w3.org/ns/activitystreams"

	nColl.Actor.Id = obj.Id

	nColl.OrderedItems = result

	return nColl, nil
}

func (obj ObjectBase) GetInReplyTo() ([]ObjectBase, error) {
	var result []ObjectBase

	query := `select inreplyto from replies where id =$1`
	rows, err := config.DB.Query(query, obj.Id)

	if err != nil {
		return result, util.MakeError(err, "GetInReplyTo")
	}

	defer rows.Close()
	for rows.Next() {
		var post ObjectBase
		if err := rows.Scan(&post.Id); err != nil {
			return result, util.MakeError(err, "GetInReplyTo")
		}

		result = append(result, post)
	}

	return result, nil
}

// TODO does attachemnts need to be an array in the activitypub structs?
func (obj ObjectBase) GetAttachment() ([]ObjectBase, error) {
	var attachments []ObjectBase
	var attachment ObjectBase

	query := `select x.id, x.type, x.name, x.href, x.mediatype, x.size, x.published from (select id, type, name, href, mediatype, size, published from activitystream where id=$1 union select id, type, name, href, mediatype, size, published from cacheactivitystream where id=$1) as x`
	_ = config.DB.QueryRow(query, obj.Id).Scan(&attachment.Id, &attachment.Type, &attachment.Name, &attachment.Href, &attachment.MediaType, &attachment.Size, &attachment.Published)

	attachments = append(attachments, attachment)
	return attachments, nil
}

func (obj ObjectBase) GetCollectionFromPath() (Collection, error) {
	var nColl Collection
	var result []ObjectBase

	var post ObjectBase
	var actor Actor

	var attch ObjectBase
	post.Attachment = append(post.Attachment, attch)

	var prev NestedObjectBase
	post.Preview = &prev

	var err error

	query := `select x.id, x.name, x.alias, x.content, x.type, x.published, x.updated, x.attributedto, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive from (select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where id like $1 and (type='Note' or type='Archive') union select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where id like $1 and (type='Note' or type='Archive')) as x order by x.updated`
	if err = config.DB.QueryRow(query, obj.Id).Scan(&post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.Updated, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive); err != nil {
		return nColl, nil
	}

	post.Sticky, _ = post.IsSticky()
	post.Locked, _ = post.IsLocked()

	post.Actor = actor.Id

	if post.InReplyTo, err = post.GetInReplyTo(); err != nil {
		return nColl, util.MakeError(err, "GetCollectionFromPath")
	}

	if post.Replies, post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetReplies(); err != nil {
		return nColl, util.MakeError(err, "GetCollectionFromPath")
	}

	if post.Attachment, err = post.Attachment[0].GetAttachment(); err != nil {
		return nColl, util.MakeError(err, "GetCollectionFromPath")
	}

	if post.Preview, err = post.Preview.GetPreview(); err != nil {
		return nColl, util.MakeError(err, "GetCollectionFromPath")
	}

	result = append(result, post)

	nColl.AtContext.Context = "https://www.w3.org/ns/activitystreams"

	nColl.Actor.Id = post.Actor

	nColl.OrderedItems = result

	return nColl, nil
}

func (obj ObjectBase) GetFromPath() (ObjectBase, error) {
	var post ObjectBase

	var attch ObjectBase
	post.Attachment = append(post.Attachment, attch)

	var prev NestedObjectBase
	post.Preview = &prev

	query := `select id, name, alias, content, type, published, attributedto, attachment, preview, actor from activitystream where id=$1 order by published desc`
	err := config.DB.QueryRow(query, obj.Id).Scan(&post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &post.Actor)

	if err != nil {
		return post, util.MakeError(err, "GetFromPath")
	}

	var postCnt int
	var imgCnt int

	post.Replies, postCnt, imgCnt, err = post.GetReplies()

	if err != nil {
		return post, util.MakeError(err, "GetFromPath")
	}

	post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetRepliesCount()

	if err != nil {
		return post, util.MakeError(err, "GetFromPath")
	}

	post.Replies.TotalItems = post.Replies.TotalItems + postCnt
	post.Replies.TotalImgs = post.Replies.TotalImgs + imgCnt
	post.Attachment, err = post.Attachment[0].GetAttachment()

	if err != nil {
		return post, util.MakeError(err, "GetFromPath")
	}

	post.Preview, err = post.Preview.GetPreview()
	return post, util.MakeError(err, "GetFromPath")
}

func (obj NestedObjectBase) GetPreview() (*NestedObjectBase, error) {
	var preview NestedObjectBase

	query := `select x.id, x.type, x.name, x.href, x.mediatype, x.size, x.published from (select id, type, name, href, mediatype, size, published from activitystream where id=$1 union select id, type, name, href, mediatype, size, published from cacheactivitystream where id=$1) as x`
	_ = config.DB.QueryRow(query, obj.Id).Scan(&preview.Id, &preview.Type, &preview.Name, &preview.Href, &preview.MediaType, &preview.Size, &preview.Published)

	return &preview, nil
}

func (obj ObjectBase) GetRepliesCount() (int, int, error) {
	var countId int
	var countImg int

	query := `select count(x.id) over(), sum(case when RTRIM(x.attachment) = '' then 0 else 1 end) over() from (select id, attachment from activitystream where id in (select id from replies where inreplyto=$1) and type='Note' union select id, attachment from cacheactivitystream where id in (select id from replies where inreplyto=$1) and type='Note') as x`

	if err := config.DB.QueryRow(query, obj.Id).Scan(&countId, &countImg); err != nil {
		return 0, 0, nil
	}

	return countId, countImg, nil
}

func (obj ObjectBase) GetReplies() (CollectionBase, int, int, error) {
	var nColl CollectionBase
	var result []ObjectBase

	var postCount int
	var attachCount int

	var rows *sql.Rows
	var err error

	query := `select count(x.id) over(), sum(case when RTRIM(x.attachment) = '' then 0 else 1 end) over(), x.id, x.name, x.alias, x.content, x.type, x.published, x.attributedto, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive from (select * from activitystream where id in (select id from replies where inreplyto=$1) and (type='Note' or type='Archive') union select * from cacheactivitystream where id in (select id from replies where inreplyto=$1) and (type='Note' or type='Archive')) as x order by x.published asc`
	if rows, err = config.DB.Query(query, obj.Id); err != nil {
		return nColl, postCount, attachCount, util.MakeError(err, "GetReplies")
	}

	defer rows.Close()
	for rows.Next() {
		var post ObjectBase
		var actor Actor

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		err = rows.Scan(&postCount, &attachCount, &post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive)

		if err != nil {
			return nColl, postCount, attachCount, util.MakeError(err, "GetReplies")
		}

		post.InReplyTo = append(post.InReplyTo, obj)

		post.Actor = actor.Id

		post.Replies, post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetRepliesReplies()

		if err != nil {
			return nColl, postCount, attachCount, util.MakeError(err, "GetReplies")
		}

		post.Attachment, err = post.Attachment[0].GetAttachment()

		if err != nil {
			return nColl, postCount, attachCount, util.MakeError(err, "GetReplies")
		}

		post.Preview, err = post.Preview.GetPreview()

		if err != nil {
			return nColl, postCount, attachCount, util.MakeError(err, "GetReplies")
		}

		result = append(result, post)
	}

	nColl.OrderedItems = result

	return nColl, postCount, attachCount, nil
}

func (obj ObjectBase) GetRepliesLimit(limit int) (CollectionBase, int, int, error) {
	var nColl CollectionBase
	var result []ObjectBase

	var postCount int
	var attachCount int

	var rows *sql.Rows
	var err error

	query := `select count(x.id) over(), sum(case when RTRIM(x.attachment) = '' then 0 else 1 end) over(), x.id, x.name, x.alias, x.content, x.type, x.published, x.attributedto, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive from (select * from activitystream where id in (select id from replies where inreplyto=$1) and type='Note' union select * from cacheactivitystream where id in (select id from replies where inreplyto=$1) and type='Note') as x order by x.published desc limit $2`
	if rows, err = config.DB.Query(query, obj.Id, limit); err != nil {
		return nColl, postCount, attachCount, util.MakeError(err, "GetRepliesLimit")
	}

	defer rows.Close()
	for rows.Next() {
		var post ObjectBase
		var actor Actor

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		err = rows.Scan(&postCount, &attachCount, &post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive)

		if err != nil {
			return nColl, postCount, attachCount, util.MakeError(err, "GetRepliesLimit")
		}

		post.InReplyTo = append(post.InReplyTo, obj)

		post.Actor = actor.Id

		post.Replies, post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetRepliesReplies()

		if err != nil {
			return nColl, postCount, attachCount, util.MakeError(err, "GetRepliesLimit")
		}

		post.Attachment, err = post.Attachment[0].GetAttachment()

		if err != nil {
			return nColl, postCount, attachCount, util.MakeError(err, "GetRepliesLimit")
		}

		post.Preview, err = post.Preview.GetPreview()

		if err != nil {
			return nColl, postCount, attachCount, util.MakeError(err, "GetRepliesLimit")
		}

		result = append(result, post)
	}

	nColl.OrderedItems = result

	sort.Sort(ObjectBaseSortAsc(nColl.OrderedItems))

	return nColl, postCount, attachCount, nil
}

func (obj ObjectBase) GetRepliesReplies() (CollectionBase, int, int, error) {
	var nColl CollectionBase
	var result []ObjectBase

	var postCount int
	var attachCount int

	var err error
	var rows *sql.Rows

	query := `select count(x.id) over(), sum(case when RTRIM(x.attachment) = '' then 0 else 1 end) over(), x.id, x.name, x.alias, x.content, x.type, x.published, x.attributedto, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive from (select * from activitystream where id in (select id from replies where inreplyto=$1) and (type='Note' or type='Archive') union select * from cacheactivitystream where id in (select id from replies where inreplyto=$1) and (type='Note' or type='Archive')) as x order by x.published asc`
	if rows, err = config.DB.Query(query, obj.Id); err != nil {
		return nColl, postCount, attachCount, util.MakeError(err, "GetRepliesReplies")
	}

	defer rows.Close()
	for rows.Next() {

		var post ObjectBase
		var actor Actor

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		err = rows.Scan(&postCount, &attachCount, &post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive)
		if err != nil {
			return nColl, postCount, attachCount, util.MakeError(err, "GetRepliesReplies")
		}

		post.InReplyTo = append(post.InReplyTo, obj)

		post.Actor = actor.Id

		post.Attachment, err = post.Attachment[0].GetAttachment()

		if err != nil {
			return nColl, postCount, attachCount, util.MakeError(err, "GetRepliesReplies")
		}

		post.Preview, err = post.Preview.GetPreview()

		if err != nil {
			return nColl, postCount, attachCount, util.MakeError(err, "GetRepliesReplies")
		}

		result = append(result, post)
	}

	nColl.OrderedItems = result

	return nColl, postCount, attachCount, nil
}

func (obj ObjectBase) GetType() (string, error) {
	var nType string

	query := `select type from activitystream where id=$1 union select type from cacheactivitystream where id=$1`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&nType); err != nil {
		return "", nil
	}

	return nType, nil
}

// GetTombstoneDocument loads the deleted timestamp for a Tombstone object so
// it can be served with a 410 Gone response as required by AS2.
func (obj ObjectBase) GetTombstoneDocument() ObjectBase {
	var deleted string

	query := `select deleted from activitystream where id=$1 and type='Tombstone' union select deleted from cacheactivitystream where id=$1 and type='Tombstone'`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&deleted); err == nil {
		obj.Deleted = deleted
	}

	obj.Type = "Tombstone"
	obj.Content = ""
	obj.Name = ""
	obj.AttributedTo = "deleted"

	return obj
}

func (obj ObjectBase) IsCached() (bool, error) {
	var nID string

	query := `select id from cacheactivitystream where id=$1`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&nID); err != nil {
		return false, util.MakeError(err, "GetType")
	}

	return true, nil
}

func (obj ObjectBase) IsLocal() (bool, error) {
	var nID string

	query := `select id from activitystream where id=$1`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&nID); err != nil {
		return false, nil
	}

	return true, nil
}

func (obj ObjectBase) IsReplyInThread(id string) (bool, error) {
	if len(obj.InReplyTo) == 0 || obj.InReplyTo[0].Id == "" {
		return false, nil
	}

	reqActivity := Activity{Id: obj.InReplyTo[0].Id}
	coll, _, err := reqActivity.CheckValid()

	if err != nil {
		return false, util.MakeError(err, "IsReplyInThread")
	}

	if len(coll.OrderedItems) == 0 {
		return false, nil
	}

	for _, e := range coll.OrderedItems[0].Replies.OrderedItems {
		if e.Id == id {
			return true, nil
		}
	}

	return false, nil
}

// TODO break this off into seperate for Cache
func (obj ObjectBase) MarkSensitive(sensitive bool) error {
	var query = `update activitystream set sensitive=$1 where id=$2`
	if _, err := config.DB.Exec(query, sensitive, obj.Id); err != nil {
		return util.MakeError(err, "MarkSensitive")
	}

	query = `update cacheactivitystream set sensitive=$1 where id=$2`
	_, err := config.DB.Exec(query, sensitive, obj.Id)
	return util.MakeError(err, "MarkSensitive")
}

func (obj ObjectBase) SetAttachmentType(_type string) error {
	datetime := time.Now().UTC().Format(time.RFC3339)

	query := `update activitystream set type=$1, deleted=$2 where id in (select attachment from activitystream where id=$3)`
	if _, err := config.DB.Exec(query, _type, datetime, obj.Id); err != nil {
		return util.MakeError(err, "SetAttachmentType")
	}

	query = `update cacheactivitystream set type=$1, deleted=$2 where id in (select attachment from cacheactivitystream  where id=$3)`
	_, err := config.DB.Exec(query, _type, datetime, obj.Id)
	return util.MakeError(err, "SetAttachmentType")
}

func (obj ObjectBase) SetAttachmentRepliesType(_type string) error {
	datetime := time.Now().UTC().Format(time.RFC3339)

	query := `update activitystream set type=$1, deleted=$2 where id in (select attachment from activitystream where id in (select id from replies where inreplyto=$3))`
	if _, err := config.DB.Exec(query, _type, datetime, obj.Id); err != nil {
		return util.MakeError(err, "SetAttachmentRepliesType")
	}

	query = `update cacheactivitystream set type=$1, deleted=$2 where id in (select attachment from cacheactivitystream where id in (select id from replies where inreplyto=$3))`
	_, err := config.DB.Exec(query, _type, datetime, obj.Id)
	return util.MakeError(err, "SetAttachmentRepliesType")
}

func (obj ObjectBase) SetPreviewType(_type string) error {
	datetime := time.Now().UTC().Format(time.RFC3339)

	query := `update activitystream set type=$1, deleted=$2 where id in (select preview from activitystream where id=$3)`
	if _, err := config.DB.Exec(query, _type, datetime, obj.Id); err != nil {
		return util.MakeError(err, "SetPreviewType")
	}

	query = `update cacheactivitystream set type=$1, deleted=$2 where id in (select preview from cacheactivitystream where id=$3)`
	_, err := config.DB.Exec(query, _type, datetime, obj.Id)
	return util.MakeError(err, "SetPreviewType")
}

func (obj ObjectBase) SetPreviewRepliesType(_type string) error {
	datetime := time.Now().UTC().Format(time.RFC3339)

	query := `update activitystream set type=$1, deleted=$2 where id in (select preview from activitystream where id in (select id from replies where inreplyto=$3))`
	if _, err := config.DB.Exec(query, _type, datetime, obj.Id); err != nil {
		return util.MakeError(err, "SetPreviewRepliesType")
	}

	query = `update cacheactivitystream set type=$1, deleted=$2 where id in (select preview from cacheactivitystream where id in (select id from replies where inreplyto=$3))`
	_, err := config.DB.Exec(query, _type, datetime, obj.Id)
	return util.MakeError(err, "SetPreviewRepliesType")
}

func (obj ObjectBase) SetType(_type string) error {
	if err := obj.SetAttachmentType(_type); err != nil {
		return util.MakeError(err, "SetType")
	}

	if err := obj.SetPreviewType(_type); err != nil {
		return util.MakeError(err, "SetType")
	}

	return obj._SetType(_type)
}

func (obj ObjectBase) _SetType(_type string) error {
	datetime := time.Now().UTC().Format(time.RFC3339)

	query := `update activitystream set type=$1, deleted=$2 where id=$3`
	if _, err := config.DB.Exec(query, _type, datetime, obj.Id); err != nil {
		return util.MakeError(err, "_SetType")
	}

	query = `update cacheactivitystream set type=$1, deleted=$2 where id=$3`
	_, err := config.DB.Exec(query, _type, datetime, obj.Id)
	return util.MakeError(err, "_SetType")
}

func (obj ObjectBase) SetRepliesType(_type string) error {
	if err := obj.SetAttachmentType(_type); err != nil {
		return util.MakeError(err, "SetRepliesType")
	}

	if err := obj.SetPreviewType(_type); err != nil {
		return util.MakeError(err, "SetRepliesType")
	}

	if err := obj._SetRepliesType(_type); err != nil {
		return util.MakeError(err, "SetRepliesType")
	}

	if err := obj.SetAttachmentRepliesType(_type); err != nil {
		return util.MakeError(err, "SetRepliesType")
	}

	if err := obj.SetPreviewRepliesType(_type); err != nil {
		return util.MakeError(err, "SetRepliesType")
	}

	return obj.SetType(_type)
}

func (obj ObjectBase) _SetRepliesType(_type string) error {
	datetime := time.Now().UTC().Format(time.RFC3339)

	var query = `update activitystream set type=$1, deleted=$2 where id in (select id from replies where inreplyto=$3)`
	if _, err := config.DB.Exec(query, _type, datetime, obj.Id); err != nil {
		return util.MakeError(err, "_SetRepliesType")
	}

	query = `update cacheactivitystream set type=$1, deleted=$2 where id in (select id from replies where inreplyto=$3)`
	_, err := config.DB.Exec(query, _type, datetime, obj.Id)
	return util.MakeError(err, "_SetRepliesType")
}

func (obj ObjectBase) TombstoneAttachment() error {
	datetime := time.Now().UTC().Format(time.RFC3339)

	query := `update activitystream set type='Tombstone', mediatype='image/png', href=$1, name='', content='', attributedto='deleted', deleted=$2 where id in (select attachment from activitystream where id=$3)`
	if _, err := config.DB.Exec(query, config.Domain+"/static/notfound.png", datetime, obj.Id); err != nil {
		return util.MakeError(err, "_SetRepliesType")
	}

	query = `update cacheactivitystream set type='Tombstone', mediatype='image/png', href=$1, name='', content='', attributedto='deleted', deleted=$2 where id in (select attachment from cacheactivitystream where id=$3)`
	_, err := config.DB.Exec(query, config.Domain+"/static/notfound.png", datetime, obj.Id)
	return util.MakeError(err, "_SetRepliesType")
}

func (obj ObjectBase) TombstoneAttachmentReplies() error {
	var attachment ObjectBase

	query := `select id from activitystream where id in (select id from replies where inreplyto=$1)`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&attachment.Id); err != nil {
		return nil
	}

	if err := attachment.DeleteAttachmentFromFile(); err != nil {
		return util.MakeError(err, "TombstoneAttachmentReplies")
	}

	if err := attachment.TombstoneAttachment(); err != nil {
		return util.MakeError(err, "TombstoneAttachmentReplies")
	}

	return nil
}

func (obj ObjectBase) TombstonePreview() error {
	datetime := time.Now().UTC().Format(time.RFC3339)

	query := `update activitystream set type='Tombstone', mediatype='image/png', href=$1, name='', content='', attributedto='deleted', deleted=$2 where id in (select preview from activitystream where id=$3)`
	if _, err := config.DB.Exec(query, config.Domain+"/static/notfound.png", datetime, obj.Id); err != nil {
		return util.MakeError(err, "TombstonePreview")
	}

	query = `update cacheactivitystream set type='Tombstone', mediatype='image/png', href=$1, name='', content='', attributedto='deleted', deleted=$2 where id in (select preview from cacheactivitystream where id=$3)`
	_, err := config.DB.Exec(query, config.Domain+"/static/notfound.png", datetime, obj.Id)
	return util.MakeError(err, "TombstonePreview")
}

func (obj ObjectBase) TombstonePreviewReplies() error {
	var attachment ObjectBase

	query := `select id from activitystream where id in (select id from replies where inreplyto=$1)`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&attachment.Id); err != nil {
		return nil
	}

	if err := attachment.DeletePreviewFromFile(); err != nil {
		return util.MakeError(err, "TombstonePreviewReplies")
	}

	if err := attachment.TombstonePreview(); err != nil {
		return util.MakeError(err, "TombstonePreviewReplies")
	}

	return nil
}

func (obj ObjectBase) Tombstone() error {
	if err := obj.DeleteReported(); err != nil {
		return util.MakeError(err, "Tombstone")
	}

	if err := obj.DeleteAttachmentFromFile(); err != nil {
		return util.MakeError(err, "Tombstone")
	}

	if err := obj.TombstoneAttachment(); err != nil {
		return util.MakeError(err, "Tombstone")
	}

	if err := obj.DeletePreviewFromFile(); err != nil {
		return util.MakeError(err, "Tombstone")
	}

	if err := obj.TombstonePreview(); err != nil {
		return util.MakeError(err, "Tombstone")
	}

	return obj._Tombstone()
}

func (obj ObjectBase) _Tombstone() error {
	datetime := time.Now().UTC().Format(time.RFC3339)

	query := `update activitystream set type='Tombstone', name='', content='', attributedto='deleted', tripcode='', deleted=$1 where id=$2`
	if _, err := config.DB.Exec(query, datetime, obj.Id); err != nil {
		return util.MakeError(err, "_Tombstone")
	}

	query = `update cacheactivitystream set type='Tombstone', name='', content='', attributedto='deleted', tripcode='',  deleted=$1 where id=$2`
	_, err := config.DB.Exec(query, datetime, obj.Id)
	return util.MakeError(err, "_Tombstone")
}

func (obj ObjectBase) TombstoneReplies() error {
	if err := obj.DeleteReported(); err != nil {
		return util.MakeError(err, "TombstoneReplies")
	}

	if err := obj.DeleteAttachmentFromFile(); err != nil {
		return util.MakeError(err, "TombstoneReplies")
	}

	if err := obj.TombstoneAttachment(); err != nil {
		return util.MakeError(err, "TombstoneReplies")
	}

	if err := obj.DeletePreviewFromFile(); err != nil {
		return util.MakeError(err, "TombstoneReplies")
	}

	if err := obj.TombstonePreview(); err != nil {
		return util.MakeError(err, "TombstoneReplies")
	}

	if err := obj._TombstoneReplies(); err != nil {
		return util.MakeError(err, "TombstoneReplies")
	}

	if err := obj.TombstoneAttachmentReplies(); err != nil {
		return util.MakeError(err, "TombstoneReplies")
	}

	if err := obj.TombstonePreviewReplies(); err != nil {
		return util.MakeError(err, "TombstoneReplies")
	}

	return obj.Tombstone()
}

func (obj ObjectBase) _TombstoneReplies() error {
	datetime := time.Now().UTC().Format(time.RFC3339)

	query := `update activitystream set type='Tombstone', name='', content='', attributedto='deleted', tripcode='', deleted=$1 where id in (select id from replies where inreplyto=$2)`
	if _, err := config.DB.Exec(query, datetime, obj.Id); err != nil {
		return util.MakeError(err, "_TombstoneReplies")
	}

	query = `update cacheactivitystream set type='Tombstone', name='', content='', attributedto='deleted', tripcode='', deleted=$1 where id in (select id from replies where inreplyto=$2)`
	_, err := config.DB.Exec(query, datetime, obj.Id)
	return util.MakeError(err, "_TombstoneReplies")
}

func (obj ObjectBase) UpdateType(_type string) error {
	query := `update activitystream set type=$2 where id=$1 and type !='Tombstone'`
	if _, err := config.DB.Exec(query, obj.Id, _type); err != nil {
		return util.MakeError(err, "UpdateType")
	}

	query = `update cacheactivitystream set type=$2 where id=$1 and type !='Tombstone'`
	_, err := config.DB.Exec(query, obj.Id, _type)
	return util.MakeError(err, "UpdateType")
}

func (obj ObjectBase) UpdatePreview(preview string) error {
	query := `update activitystream set preview=$1 where attachment=$2`
	_, err := config.DB.Exec(query, preview, obj.Id)
	return util.MakeError(err, "UpdatePreview")
}

func (obj ObjectBase) Write() (ObjectBase, error) {
	id, err := util.CreateUniqueID(obj.Actor)
	if err != nil {
		return obj, util.MakeError(err, "Write")
	}

	obj.Id = fmt.Sprintf("%s/%s", obj.Actor, id)
	// TODO: decide if ID's should be unique per instance
	// TODO: evaluate collisions
	if obj.Actor == config.Domain+"/bint" {
		re := regexp.MustCompile(`id:HiddenID`)
		if !re.MatchString(obj.Alias) {
			var threadid string
			op := len(obj.InReplyTo) - 1
			if op >= 0 {
				if obj.InReplyTo[op].Id == "" {
					threadid = obj.Id
				} else {
					threadid = obj.InReplyTo[0].Id
				}
			}
			input := []byte(obj.Alias + threadid)
			hasher := sha256.New()
			hasher.Write(input)
			sha := base64.URLEncoding.EncodeToString(hasher.Sum(nil))

			r := []rune(sha)
			trunc := r[:8]
			uniqID := string(trunc)

			re = regexp.MustCompile(`id:\S*`)
			obj.Alias = re.ReplaceAllString(obj.Alias, "id:"+uniqID)
		}
	}

	if len(obj.Attachment) > 0 {
		if obj.Preview != nil && obj.Preview.Href != "" {
			id, err := util.CreateUniqueID(obj.Actor)
			if err != nil {
				return obj, util.MakeError(err, "Write")
			}

			obj.Preview.Id = fmt.Sprintf("%s/%s", obj.Actor, id)
			obj.Preview.Published = time.Now().UTC()
			obj.Preview.Updated = time.Now().UTC()
			obj.Preview.AttributedTo = obj.Id
			if err := obj.Preview.WritePreview(); err != nil {
				return obj, util.MakeError(err, "Write")
			}
		}
		for i := range obj.Attachment {
			id, err := util.CreateUniqueID(obj.Actor)
			if err != nil {
				return obj, util.MakeError(err, "Write")
			}

			obj.Attachment[i].Id = fmt.Sprintf("%s/%s", obj.Actor, id)
			obj.Attachment[i].Published = time.Now().UTC()
			obj.Attachment[i].Updated = time.Now().UTC()
			obj.Attachment[i].AttributedTo = obj.Id
			obj.Attachment[i].WriteAttachment()
			obj.WriteWithAttachment(obj.Attachment[i])
		}
	} else {
		if err := obj._Write(); err != nil {
			return obj, util.MakeError(err, "Write")
		}
	}

	if err := obj.WriteReply(); err != nil {
		return obj, util.MakeError(err, "Write")
	}

	err = obj.WriteWallet()
	return obj, util.MakeError(err, "Write")
}

func (obj ObjectBase) _Write() error {
	obj.Name = util.EscapeString(obj.Name)
	obj.Content = util.EscapeString(obj.Content)
	obj.AttributedTo = util.EscapeString(obj.AttributedTo)
	obj.Alias = util.EscapeString(obj.Alias)

	query := `insert into activitystream (id, type, name, alias, content, published, updated, attributedto, actor, tripcode, sensitive) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`
	_, err := config.DB.Exec(query, obj.Id, obj.Type, obj.Name, obj.Alias, obj.Content, obj.Published, obj.Updated, obj.AttributedTo, obj.Actor, obj.TripCode, obj.Sensitive)

	return util.MakeError(err, "_Write")
}

func (obj ObjectBase) WriteAttachment() error {
	query := `insert into activitystream (id, type, name, href, published, updated, attributedTo, mediatype, size) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`
	_, err := config.DB.Exec(query, obj.Id, obj.Type, obj.Name, obj.Href, obj.Published, obj.Updated, obj.AttributedTo, obj.MediaType, obj.Size)

	return util.MakeError(err, "WriteAttachment")
}

func (obj ObjectBase) WriteAttachmentCache() error {
	var id string

	if obj.Id == "" {
		return nil
	}

	query := `select id from cacheactivitystream where id=$1`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&id); err != nil {
		if obj.Updated.IsZero() {
			obj.Updated = obj.Published
		}

		query = `insert into cacheactivitystream (id, type, name, href, published, updated, attributedTo, mediatype, size) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`
		_, err = config.DB.Exec(query, obj.Id, obj.Type, obj.Name, obj.Href, obj.Published, obj.Updated, obj.AttributedTo, obj.MediaType, obj.Size)
		return util.MakeError(err, "WriteAttachmentCache")
	}

	return nil
}

func (obj ObjectBase) _WriteCache() error {
	var id string

	// A cache row is keyed by object id; entries without one (placeholder
	// items in remote collections) would insert unusable all-null rows.
	if obj.Id == "" {
		return nil
	}

	obj.Name = util.EscapeString(obj.Name)
	obj.Content = util.EscapeString(obj.Content)
	obj.AttributedTo = util.EscapeString(obj.AttributedTo)

	query := `select id from cacheactivitystream where id=$1`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&id); err != nil {
		if obj.Updated.IsZero() {
			obj.Updated = obj.Published
		}

		query = `insert into cacheactivitystream (id, type, name, content, published, updated, attributedto, actor, tripcode, sensitive) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`
		_, err = config.DB.Exec(query, obj.Id, obj.Type, obj.Name, obj.Content, obj.Published, obj.Updated, obj.AttributedTo, obj.Actor, obj.TripCode, obj.Sensitive)
		return util.MakeError(err, "_WriteCache")
	}

	return nil
}

// PreviewID reads the preview reference without assuming the property is
// present: a standard server sends a Note with attachments and no "preview"
// at all, which leaves the pointer nil and crashed the inbox worker while it
// stored the attachment row.
func (obj ObjectBase) PreviewID() string {
	if obj.Preview == nil {
		return ""
	}

	return obj.Preview.Id
}

func (obj ObjectBase) WriteCacheWithAttachment(attachment ObjectBase) error {
	var id string

	if obj.Id == "" {
		return nil
	}

	obj.Name = util.EscapeString(obj.Name)
	obj.Content = util.EscapeString(obj.Content)
	obj.AttributedTo = util.EscapeString(obj.AttributedTo)

	query := `select id from cacheactivitystream where id=$1`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&id); err != nil {
		if obj.Updated.IsZero() {
			obj.Updated = obj.Published
		}

		query = `insert into cacheactivitystream (id, type, name, content, attachment, preview, published, updated, attributedto, actor, tripcode, sensitive) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`
		_, err = config.DB.Exec(query, obj.Id, obj.Type, obj.Name, obj.Content, attachment.Id, obj.PreviewID(), obj.Published, obj.Updated, obj.AttributedTo, obj.Actor, obj.TripCode, obj.Sensitive)
		return util.MakeError(err, "WriteCacheWithAttachment")
	}

	return nil
}

func (obj NestedObjectBase) WritePreview() error {
	query := `insert into activitystream (id, type, name, href, published, updated, attributedTo, mediatype, size) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`
	_, err := config.DB.Exec(query, obj.Id, obj.Type, obj.Name, obj.Href, obj.Published, obj.Updated, obj.AttributedTo, obj.MediaType, obj.Size)
	return util.MakeError(err, "WritePreview")
}

func (obj NestedObjectBase) WritePreviewCache() error {
	var id string

	if obj.Id == "" {
		return nil
	}

	query := `select id from cacheactivitystream where id=$1`
	err := config.DB.QueryRow(query, obj.Id).Scan(&id)
	if err != nil {
		if obj.Updated.IsZero() {
			obj.Updated = obj.Published
		}

		query = `insert into cacheactivitystream (id, type, name, href, published, updated, attributedTo, mediatype, size) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`
		_, err = config.DB.Exec(query, obj.Id, obj.Type, obj.Name, obj.Href, obj.Published, obj.Updated, obj.AttributedTo, obj.MediaType, obj.Size)
		return util.MakeError(err, "WritePreviewCache")
	}

	return nil
}

func (obj ObjectBase) WriteReply() error {
	for i, e := range obj.InReplyTo {
		if isOP, err := obj.CheckIfOP(); !isOP && i == 0 {
			var nObj ObjectBase
			nObj.Id = e.Id

			nType, err := nObj.GetType()
			if err != nil {
				return util.MakeError(err, "WriteReply")
			}

			if nType == "Archive" {
				if err := obj.UpdateType("Archive"); err != nil {
					return util.MakeError(err, "WriteReply")
				}
			}
		} else if err != nil {
			return util.MakeError(err, "WriteReply")
		}

		var id string

		query := `select id from replies where id=$1 and inreplyto=$2`
		if err := config.DB.QueryRow(query, obj.Id, e.Id).Scan(&id); err != nil {
			query := `insert into replies (id, inreplyto) values ($1, $2)`
			if _, err := config.DB.Exec(query, obj.Id, e.Id); err != nil {
				return util.MakeError(err, "WriteReply")
			}
		}

		update := true
		for _, o := range obj.Option {
			if o == "sage" || o == "nokosage" {
				update = false
				break
			}
		}

		if update {
			if err := e.WriteUpdate(obj.Published); err != nil {
				return util.MakeError(err, "WriteReply")
			}
		}
	}

	if len(obj.InReplyTo) == 0 {
		var id string

		query := `select id from replies where id=$1 and inreplyto=''`
		if err := config.DB.QueryRow(query, obj.Id).Scan(&id); err != nil {
			query := `insert into replies (id, inreplyto) values ($1, $2)`
			if _, err := config.DB.Exec(query, obj.Id, ""); err != nil {
				return util.MakeError(err, "WriteReply")
			}
		}
	}

	return nil
}

func (obj ObjectBase) WriteCache() (ObjectBase, error) {
	if isBlacklisted, err, regex := util.IsPostBlacklist(obj.Content); err != nil || isBlacklisted {
		config.Log.Println("Blacklist post blocked \nRegex: " + regex + "\n" + obj.Content)
		return obj, util.MakeError(err, "WriteObjectToCache")
	}

	// A cache row that cannot be written (an over-long identifier, a broken
	// attachment reference) must surface: swallowing it made the inbox answer
	// 200 while the note was never stored, so the sending server never
	// retried and the post was lost without a trace.
	if len(obj.Attachment) > 0 {
		if obj.Preview != nil && obj.Preview.Href != "" {
			if err := obj.Preview.WritePreviewCache(); err != nil {
				return obj, err
			}
		}

		for i, _ := range obj.Attachment {
			if err := obj.Attachment[i].WriteAttachmentCache(); err != nil {
				return obj, err
			}

			if err := obj.WriteCacheWithAttachment(obj.Attachment[i]); err != nil {
				return obj, err
			}
		}
	} else {
		if err := obj._WriteCache(); err != nil {
			return obj, err
		}
	}

	if err := obj.WriteReply(); err != nil {
		return obj, err
	}

	if obj.Replies.OrderedItems != nil {
		for _, e := range obj.Replies.OrderedItems {
			if e.Id == "" {
				continue
			}

			// Nested replies are best effort: their absence must not discard
			// the note that was just cached.
			if _, err := e.WriteCache(); err != nil {
				config.Log.Printf("failed to cache nested reply %s: %v", e.Id, err)
			}
		}
	}

	return obj, nil
}

func (obj ObjectBase) WriteUpdate(updated time.Time) error {
	query := `update activitystream set updated=$1 where id=$2`
	if _, err := config.DB.Exec(query, updated, obj.Id); err != nil {
		return util.MakeError(err, "WriteUpdate")
	}

	query = `update cacheactivitystream set updated=$1 where id=$2`
	_, err := config.DB.Exec(query, updated, obj.Id)
	return util.MakeError(err, "WriteUpdate")
}

// RefreshCache applies an Update activity to an already cached object.
// Unknown objects are ignored so that updates can never introduce content.
func (obj ObjectBase) RefreshCache() error {
	var id string

	query := `select id from cacheactivitystream where id=$1`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&id); err != nil {
		return nil
	}

	if obj.Updated.IsZero() {
		obj.Updated = time.Now().UTC()
	}

	name := util.EscapeString(obj.Name)
	content := util.EscapeString(obj.Content)

	query = `update cacheactivitystream set type=$2, name=$3, content=$4, updated=$5 where id=$1`
	_, err := config.DB.Exec(query, obj.Id, obj.Type, name, content, obj.Updated)

	return util.MakeError(err, "RefreshCache")
}

func (obj ObjectBase) WriteWallet() error {
	for _, e := range obj.Option {
		if e == "wallet" {
			for _, w := range obj.Wallet {
				query := `insert into wallet (id, type, address) values ($1, $2, $3)`
				if _, err := config.DB.Exec(query, obj.Id, w.Type, w.Address); err != nil {
					return util.MakeError(err, "WriteWallet")
				}
			}
			return nil
		}
	}

	return nil
}

func (obj ObjectBase) WriteWithAttachment(attachment ObjectBase) {
	obj.Name = util.EscapeString(obj.Name)
	obj.Content = util.EscapeString(obj.Content)
	obj.AttributedTo = util.EscapeString(obj.AttributedTo)

	query := `insert into activitystream (id, type, name, alias, content, attachment, preview, published, updated, attributedto, actor, tripcode, sensitive) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`
	_, e := config.DB.Exec(query, obj.Id, obj.Type, obj.Name, obj.Alias, obj.Content, attachment.Id, obj.PreviewID(), obj.Published, obj.Updated, obj.AttributedTo, obj.Actor, obj.TripCode, obj.Sensitive)

	if e != nil {
		config.Log.Println("error inserting new activity with attachment")
		panic(e)
	}
}

func (obj ObjectBase) MarkSticky(actorID string) error {
	var count int

	var query = `select count(id) from replies where inreplyto='' and id=$1`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&count); err != nil {
		return util.MakeError(err, "MarkSticky")
	}

	if count == 1 {
		var nCount int
		query = `select count(activity_id) from sticky where activity_id=$1`
		if err := config.DB.QueryRow(query, obj.Id).Scan(&nCount); err != nil {
			return util.MakeError(err, "MarkSticky")
		}

		if nCount > 0 {
			query = `delete from sticky where activity_id=$1`
			if _, err := config.DB.Exec(query, obj.Id); err != nil {
				return util.MakeError(err, "MarkSticky")
			}
		} else {
			query = `insert into sticky (actor_id, activity_id) values ($1, $2)`
			if _, err := config.DB.Exec(query, actorID, obj.Id); err != nil {
				return util.MakeError(err, "MarkSticky")
			}
		}
	}

	return nil
}

func (obj ObjectBase) MarkLocked(actorID string) error {
	var count int

	var query = `select count(id) from replies where inreplyto='' and id=$1`
	if err := config.DB.QueryRow(query, obj.Id).Scan(&count); err != nil {
		return util.MakeError(err, "MarkLocked")
	}

	if count == 1 {
		var nCount int

		query = `select count(activity_id) from locked where activity_id=$1`
		if err := config.DB.QueryRow(query, obj.Id).Scan(&nCount); err != nil {
			return util.MakeError(err, "MarkLocked")
		}

		if nCount > 0 {
			query = `delete from locked where activity_id=$1`
			if _, err := config.DB.Exec(query, obj.Id); err != nil {
				return util.MakeError(err, "MarkLocked")
			}
		} else {
			query = `insert into locked (actor_id, activity_id) values ($1, $2)`
			if _, err := config.DB.Exec(query, actorID, obj.Id); err != nil {
				return util.MakeError(err, "MarkLocked")
			}
		}
	}

	return nil
}

func (obj ObjectBase) IsSticky() (bool, error) {
	var count int

	query := `select count(activity_id) from sticky where activity_id=$1 `
	if err := config.DB.QueryRow(query, obj.Id).Scan(&count); err != nil {
		return false, util.MakeError(err, "IsSticky")
	}

	if count != 0 {
		return true, nil
	}

	return false, nil
}

func (obj ObjectBase) IsLocked() (bool, error) {
	var count int

	query := `select count(activity_id) from locked where activity_id=$1 `
	if err := config.DB.QueryRow(query, obj.Id).Scan(&count); err != nil {
		return false, util.MakeError(err, "IsSticky")
	}

	if count != 0 {
		return true, nil
	}

	return false, nil
}

func (obj ObjectBase) SendEmailNotify() error {
	if setup := util.IsEmailSetup(); !setup {
		return nil
	}

	actor, _ := GetActorFromDB(obj.Actor)

	from := config.SiteEmail
	user := config.SiteEmailUsername
	pass := config.SiteEmailPassword
	to := config.SiteEmailNotifyTo
	posturl := config.Domain + "/" + actor.Name + "/" + util.ShortURL(actor.Outbox, obj.Id)
	// If preview exists assume type image and use that
	// Else if no preview and Object.Attachment exists
	// check if video/audio to use correct element
	// Else if neither fall back to direct link
	var attachment string
	if obj.Attachment != nil {
		switch {
		case strings.Contains(obj.Attachment[0].MediaType, "video"):
			attachment = "<video controls style=\"max-width: 250px; max-height: 250px;\" src=\"" + obj.Attachment[0].Href + "\">Video is not supported.</video><br>" + obj.Attachment[0].Name + "<br>"
		case strings.Contains(obj.Attachment[0].MediaType, "audio"):
			attachment = "<audio controls style=\"max-width: 250px; max-height: 250px;\" src=\"" + obj.Attachment[0].Href + "\">Audio is not supported.</audio><br>" + obj.Attachment[0].Name + "<br>"
		case strings.Contains(obj.Attachment[0].MediaType, "image"):
			attachment = "<img src='" + obj.Preview.Href + "'><br>" + obj.Attachment[0].Name + "<br>"
		default:
			attachment = "Unknown attachment: <a href='" + obj.Attachment[0].Href + "'>" + obj.Attachment[0].Name + "</a>"
		}
	}
	//mime := ""
	//body := fmt.Sprintf("New post: %s\n\n--- Post ---\n%s\n", config.Domain+"/"+actor.Name+"/"+util.ShortURL(actor.Outbox, obj.Id), obj.Content)
	mime := "MIME-version: 1.0;\nContent-Type: text/html; charset=\"UTF-8\";"
	body := fmt.Sprintf("<html><body>New post: <a href='%s'>%s</a><br><br>%s<br><br><b>%s %s</b><br>%s<br><pre>%s</pre></body></html>", posturl, posturl, attachment, obj.AttributedTo, obj.TripCode, obj.Name, obj.Content)

	msg := "From: " + config.InstanceName + " <" + from + ">\n" +
		"To: " + to + "\n" +
		"Subject: IB Post\n" +
		mime + "\n\n" + body
	err := smtp.SendMail(config.SiteEmailServer+":"+config.SiteEmailPort,
		smtp.PlainAuth(from, user, pass, config.SiteEmailServer),
		from, []string{to}, []byte(msg))

	return util.MakeError(err, "SendEmailNotify")
}
