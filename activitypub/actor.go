package activitypub

import (
	"crypto"
	crand "crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/ioutil"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
	"github.com/gofiber/fiber/v2"
)

var ActorCache = make(map[string]Actor)

func (actor Actor) AddFollower(follower string) error {
	query := `insert into follower (id, follower) values ($1, $2)`
	_, err := config.DB.Exec(query, actor.Id, follower)
	return util.MakeError(err, "AddFollwer")
}

func (actor Actor) ActivitySign(signature string) (string, error) {
	if actor.PublicKey.Id == "" {
		actor, _ = GetActorFromDB(actor.Id)
	}

	var file string

	query := `select file from publicKeyPem where id=$1 `
	if err := config.DB.QueryRow(query, actor.PublicKey.Id).Scan(&file); err != nil {
		return "", util.MakeError(err, "ActivitySign")
	}

	file = strings.ReplaceAll(file, "public.pem", "private.pem")

	_, err := os.Stat(file)
	if err != nil {
		config.Log.Println(`\n Unable to locate private key. Now,
this means that you are now missing the proof that you are the
owner of the "` + actor.Name + `" board. If you are the developer,
then your job is just as easy as generating a new keypair, but
if this board is live, then you'll also have to convince the other
owners to switch their public keys for you so that they will start
accepting your posts from your board from this site. Good luck ;)`)
		return "", util.MakeError(err, "ActivitySign")
	}

	var publickey []byte

	if publickey, err = ioutil.ReadFile(file); err != nil {
		return "", util.MakeError(err, "ActivitySign")
	}

	block, _ := pem.Decode(publickey)
	pub, _ := x509.ParsePKCS1PrivateKey(block.Bytes)
	rng := crand.Reader
	hashed := sha256.New()
	hashed.Write([]byte(signature))
	cipher, _ := rsa.SignPKCS1v15(rng, pub, crypto.SHA256, hashed.Sum(nil))

	return base64.StdEncoding.EncodeToString(cipher), nil
}

func (actor Actor) ArchivePosts() error {
	if actor.Id != "" && actor.Id != config.Domain {
		col, err := actor.GetAllArchive(165)

		if err != nil {
			return util.MakeError(err, "ArchivePosts")
		}

		for _, e := range col.OrderedItems {
			for _, k := range e.Replies.OrderedItems {
				if err := k.UpdateType("Archive"); err != nil {
					return util.MakeError(err, "ArchivePosts")
				}
			}

			if err := e.UpdateType("Archive"); err != nil {
				return util.MakeError(err, "ArchivePosts")
			}
		}
	}

	return nil
}

func (actor Actor) AutoFollow() error {
	nActor, _ := GetActor(actor.Id)
	following, err := nActor.GetFollowing()

	if err != nil {
		return util.MakeError(err, "AutoFollow")
	}

	follower, err := nActor.GetFollower()

	if err != nil {
		return util.MakeError(err, "AutoFollow")
	}

	isFollowing := false

	for _, e := range follower {
		for _, k := range following {
			if e.Id == k.Id {
				isFollowing = true
			}
		}

		if !isFollowing && e.Id != config.Domain && e.Id != nActor.Id {
			followActivity, err := nActor.MakeFollowActivity(e.Id)

			if err != nil {
				return util.MakeError(err, "AutoFollow")
			}

			nActor, err := FingerActor(e.Id)

			if err != nil {
				return util.MakeError(err, "AutoFollow")
			}

			if nActor.Id != "" {
				followActivity.MakeRequestOutbox()
			}
		}
	}

	return nil
}

func (actor Actor) DeleteCache() error {
	query := `select id from cacheactivitystream where id in (select id from cacheactivitystream where actor=$1 and id in (select id from replies where inreplyto='')) `
	rows, err := config.DB.Query(query, actor.Id)

	if err != nil {
		return util.MakeError(err, "DeleteCache")
	}

	defer rows.Close()
	for rows.Next() {
		var obj ObjectBase
		if err := rows.Scan(&obj.Id); err != nil {
			return util.MakeError(err, "DeleteCache")
		}

		if err := obj.Delete(); err != nil {
			return util.MakeError(err, "DeleteCache")
		}
	}

	return nil
}

func (actor Actor) GetAllArchive(offset int) (Collection, error) {
	var nColl Collection
	var result []ObjectBase

	query := `select x.id, x.updated from (select id, updated from activitystream where actor=$1 and id in (select id from replies where inreplyto='') and type='Note' union select id, updated from activitystream where actor in (select following from following where id=$1) and id in (select id from replies where inreplyto='') and type='Note' union select id, updated from cacheactivitystream where actor in (select following from following where id=$1) and id in (select id from replies where inreplyto='') and type='Note' union select id, updated from cacheactivitystream where actor=$1 and id in (select id from replies where inreplyto='') and type='Note') as x order by x.updated desc offset $2`
	rows, err := config.DB.Query(query, actor.Id, offset)

	if err != nil {
		return nColl, util.MakeError(err, "GetAllArchive")
	}

	defer rows.Close()
	for rows.Next() {
		var post ObjectBase

		if err := rows.Scan(&post.Id, &post.Updated); err != nil {
			return nColl, util.MakeError(err, "GetAllArchive")
		}

		post.Replies, _, _, err = post.GetReplies()

		result = append(result, post)
	}

	nColl.AtContext.Context = "https://www.w3.org/ns/activitystreams"

	nColl.OrderedItems = result

	return nColl, nil
}

func (actor Actor) GetAutoSubscribe() (bool, error) {
	var subscribed bool

	query := `select autosubscribe from actor where id=$1`
	if err := config.DB.QueryRow(query, actor.Id).Scan(&subscribed); err != nil {
		return false, util.MakeError(err, "GetAutoSubscribe")
	}

	return subscribed, nil
}

func (actor Actor) GetCatalogCollection() (Collection, error) {
	var nColl Collection
	var result []ObjectBase

	var err error
	var rows *sql.Rows

	query := `select x.id, x.name, x.content, x.type, x.published, x.updated, x.attributedto, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive from (select id, name, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where actor=$1 and id in (select id from replies where inreplyto='') and type='Note' and id not in (select activity_id from sticky where actor_id=$1) union select id, name, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where actor in (select following from following where id=$1) and id in (select id from replies where inreplyto='') and type='Note' and id not in (select activity_id from sticky where actor_id=$1) union select id, name, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where actor in (select following from following where id=$1) and id in (select id from replies where inreplyto='') and type='Note' and id not in (select activity_id from sticky where actor_id=$1) union select id, name, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where actor=$1 and id in (select id from replies where inreplyto='') and type='Note' and id not in (select activity_id from sticky where actor_id=$1)) as x order by x.updated desc limit 165`

	if rows, err = config.DB.Query(query, actor.Id); err != nil {
		return nColl, util.MakeError(err, "GetCatalogCollection")
	}

	stickies, _ := actor.GetStickies()

	for _, e := range stickies.OrderedItems {
		result = append(result, e)
	}

	defer rows.Close()
	for rows.Next() {
		var post ObjectBase
		var actor Actor

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		err = rows.Scan(&post.Id, &post.Name, &post.Content, &post.Type, &post.Published, &post.Updated, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive)

		if err != nil {
			return nColl, util.MakeError(err, "GetCatalogCollection")
		}

		post.Locked, _ = post.IsLocked()
		post.Actor = actor.Id

		var replies CollectionBase

		post.Replies = replies

		post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetRepliesCount()

		if err != nil {
			return nColl, util.MakeError(err, "GetCatalogCollection")
		}

		post.Attachment, err = post.Attachment[0].GetAttachment()

		if err != nil {
			return nColl, util.MakeError(err, "GetCatalogCollection")
		}

		post.Preview, err = post.Preview.GetPreview()

		if err != nil {
			return nColl, util.MakeError(err, "GetCatalogCollection")
		}

		result = append(result, post)
	}

	nColl.AtContext.Context = "https://www.w3.org/ns/activitystreams"

	nColl.OrderedItems = result

	return nColl, nil
}

func (actor Actor) GetCollectionPage(page int) (Collection, error) {
	var nColl Collection
	var result []ObjectBase

	var err error
	var rows *sql.Rows

	query := `select count (x.id) over(), x.id, x.name, x.alias, x.content, x.type, x.published, x.updated, x.attributedto, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive from (select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where actor=$1 and id in (select id from replies where inreplyto='') and type='Note' and id not in (select activity_id from sticky where actor_id=$1) union select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where actor in (select following from following where id=$1) and id in (select id from replies where inreplyto='') and type='Note' and id not in (select activity_id from sticky where actor_id=$1) union select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where id not in (select activity_id from sticky where actor_id=$1) and actor in (select following from following where id=$1) and id in (select id from replies where inreplyto='') and type='Note' union select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where id not in (select activity_id from sticky where actor_id=$1) and actor=$1 and id in (select id from replies where inreplyto='') and type='Note') as x order by x.updated desc limit $2 offset $3`

	limit := 15

	if page == 0 {
		stickies, _ := actor.GetStickies()
		limit = limit - stickies.TotalItems

		for _, e := range stickies.OrderedItems {
			result = append(result, e)
		}
	}

	offset := page * limit

	if rows, err = config.DB.Query(query, actor.Id, limit, offset); err != nil {
		return nColl, util.MakeError(err, "GetCollectionPage")
	}

	var count int
	defer rows.Close()
	for rows.Next() {
		var post ObjectBase
		var actor Actor

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		err = rows.Scan(&count, &post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.Updated, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive)

		if err != nil {
			return nColl, util.MakeError(err, "GetCollectionPage")
		}

		post.Locked, _ = post.IsLocked()
		post.Actor = actor.Id

		post.Replies, post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetRepliesLimit(5)

		if err != nil {
			return nColl, util.MakeError(err, "GetCollectionPage")
		}

		post.Attachment, err = post.Attachment[0].GetAttachment()

		if err != nil {
			return nColl, util.MakeError(err, "GetCollectionPage")
		}

		post.Preview, err = post.Preview.GetPreview()

		if err != nil {
			return nColl, util.MakeError(err, "GetCollectionPage")
		}

		result = append(result, post)
	}

	nColl.AtContext.Context = "https://www.w3.org/ns/activitystreams"

	nColl.TotalItems = count

	nColl.OrderedItems = result

	return nColl, nil
}

// GetMentionsCollection returns notes addressed to this actor by answering a
// parent that is not part of any local thread. They are remote interactions:
// the original attributedTo is preserved, and they are kept out of the board
// feed because they are not posts of this board.
func (actor Actor) GetMentionsCollection(page int) (Collection, error) {
	var nColl Collection
	var result []ObjectBase

	var err error
	var rows *sql.Rows

	query := `select count (x.id) over(), x.id, x.name, x.alias, x.content, x.type, x.published, x.updated, x.attributedto, x.parent, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive from (select c.id, c.name, c.alias, c.content, c.type, c.published, c.updated, c.attributedto, r.inreplyto as parent, c.attachment, c.preview, c.actor, c.tripcode, c.sensitive from cacheactivitystream c join replies r on r.id=c.id where c.actor=$1 and c.type='Note' and r.inreplyto <> '' and not exists (select 1 from replies p where p.id = r.inreplyto) union select c.id, c.name, c.alias, c.content, c.type, c.published, c.updated, c.attributedto, r.inreplyto as parent, c.attachment, c.preview, c.actor, c.tripcode, c.sensitive from activitystream c join replies r on r.id=c.id where c.actor=$1 and c.type='Note' and r.inreplyto <> '' and not exists (select 1 from replies p where p.id = r.inreplyto)) as x order by x.updated desc limit $2 offset $3`

	limit := 15
	offset := page * limit

	if rows, err = config.DB.Query(query, actor.Id, limit, offset); err != nil {
		return nColl, util.MakeError(err, "GetMentionsCollection")
	}

	var count int
	defer rows.Close()

	for rows.Next() {
		var post ObjectBase
		var board Actor

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		var parent string

		err = rows.Scan(&count, &post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.Updated, &post.AttributedTo, &parent, &post.Attachment[0].Id, &post.Preview.Id, &board.Id, &post.TripCode, &post.Sensitive)

		if err != nil {
			return nColl, util.MakeError(err, "GetMentionsCollection")
		}

		post.InReplyTo = append(post.InReplyTo, ObjectBase{Id: parent})
		post.Locked, _ = post.IsLocked()
		post.Actor = board.Id

		post.Replies, post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetRepliesLimit(5)

		if err != nil {
			return nColl, util.MakeError(err, "GetMentionsCollection")
		}

		post.Attachment, err = post.Attachment[0].GetAttachment()

		if err != nil {
			return nColl, util.MakeError(err, "GetMentionsCollection")
		}

		post.Preview, err = post.Preview.GetPreview()

		if err != nil {
			return nColl, util.MakeError(err, "GetMentionsCollection")
		}

		result = append(result, post)
	}

	nColl.AtContext.Context = "https://www.w3.org/ns/activitystreams"
	nColl.Type = "OrderedCollection"
	nColl.Id = actor.Id + "/mentions"
	nColl.TotalItems = count
	nColl.TotalImgs, err = actor.GetImgTotal()

	if err != nil {
		return nColl, util.MakeError(err, "GetMentionsCollection")
	}

	nColl.OrderedItems = result

	return nColl, nil
}

// GetMentionsTotal counts the remote interactions kept out of the board feed.
func (actor Actor) GetMentionsTotal() (int, error) {
	var count int

	query := `select count(*) from (select c.id from cacheactivitystream c join replies r on r.id=c.id where c.actor=$1 and c.type='Note' and r.inreplyto <> '' and not exists (select 1 from replies p where p.id = r.inreplyto) union select c.id from activitystream c join replies r on r.id=c.id where c.actor=$1 and c.type='Note' and r.inreplyto <> '' and not exists (select 1 from replies p where p.id = r.inreplyto)) as x`

	if err := config.DB.QueryRow(query, actor.Id).Scan(&count); err != nil {
		return count, util.MakeError(err, "GetMentionsTotal")
	}

	return count, nil
}

func (actor Actor) GetCollection() (Collection, error) {
	var nColl Collection
	var result []ObjectBase

	query := `select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where actor=$1 and id in (select id from replies where inreplyto='') and type='Note' order by updated desc`
	rows, err := config.DB.Query(query, actor.Id)

	if err != nil {
		return nColl, util.MakeError(err, "GetCollection")
	}

	defer rows.Close()
	for rows.Next() {
		var post ObjectBase
		var actor Actor

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		if err := rows.Scan(&post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.Updated, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive); err != nil {
			return nColl, util.MakeError(err, "GetCollection")
		}

		post.Sticky, _ = post.IsSticky()
		post.Locked, _ = post.IsLocked()

		post.Actor = actor.Id

		post.Replies, post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetReplies()

		if err != nil {
			return nColl, util.MakeError(err, "GetCollection")
		}

		post.Attachment, err = post.Attachment[0].GetAttachment()

		if err != nil {
			return nColl, util.MakeError(err, "GetCollection")
		}

		post.Preview, err = post.Preview.GetPreview()

		if err != nil {
			return nColl, util.MakeError(err, "GetCollection")
		}

		result = append(result, post)
	}

	nColl.AtContext.Context = "https://www.w3.org/ns/activitystreams"

	nColl.OrderedItems = result

	return nColl, nil
}

func (actor Actor) GetCollectionType(nType string) (Collection, error) {
	var nColl Collection
	var result []ObjectBase

	query := `select x.id, x.name, x.alias, x.content, x.type, x.published, x.updated, x.attributedto, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive from (select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where actor=$1 and id in (select id from replies where inreplyto='') and type=$2 union select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where actor in (select following from following where id=$1) and id in (select id from replies where inreplyto='') and type=$2 union select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where actor in (select following from following where id=$1) and id in (select id from replies where inreplyto='') and type=$2 union select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where actor=$1 and id in (select id from replies where inreplyto='') and type=$2) as x order by x.updated desc`
	rows, err := config.DB.Query(query, actor.Id, nType)
	if err != nil {
		return nColl, util.MakeError(err, "GetCollectionType")
	}

	defer rows.Close()
	for rows.Next() {
		var post ObjectBase
		var actor Actor

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		if err := rows.Scan(&post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.Updated, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive); err != nil {
			return nColl, util.MakeError(err, "GetCollectionType")
		}

		post.Actor = actor.Id

		var replies CollectionBase

		post.Replies = replies

		post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetRepliesCount()
		if err != nil {
			return nColl, util.MakeError(err, "GetCollectionType")
		}

		post.Attachment, err = post.Attachment[0].GetAttachment()
		if err != nil {
			return nColl, util.MakeError(err, "GetCollectionType")
		}

		post.Preview, err = post.Preview.GetPreview()
		if err != nil {
			return nColl, util.MakeError(err, "GetCollectionType")
		}

		result = append(result, post)
	}

	nColl.OrderedItems = result

	return nColl, nil
}

func (actor Actor) GetCollectionTypeLimit(nType string, limit int) (Collection, error) {
	var nColl Collection
	var result []ObjectBase

	query := `select x.id, x.name, x.alias, x.content, x.type, x.published, x.updated, x.attributedto, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive from (select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where actor=$1 and id in (select id from replies where inreplyto='') and type=$2 union select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where actor in (select following from following where id=$1) and id in (select id from replies where inreplyto='') and type=$2 union select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where actor in (select following from following where id=$1) and id in (select id from replies where inreplyto='') and type=$2 union select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where actor=$1 and id in (select id from replies where inreplyto='') and type=$2) as x order by x.updated desc limit $3`
	rows, err := config.DB.Query(query, actor.Id, nType, limit)

	if err != nil {
		return nColl, util.MakeError(err, "GetCollectionTypeLimit")
	}

	defer rows.Close()
	for rows.Next() {
		var post ObjectBase
		var actor Actor

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		if err := rows.Scan(&post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.Updated, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive); err != nil {
			return nColl, util.MakeError(err, "GetCollectionTypeLimit")
		}

		post.Actor = actor.Id

		var replies CollectionBase

		post.Replies = replies

		post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetRepliesCount()
		if err != nil {
			return nColl, util.MakeError(err, "GetCollectionTypeLimit")
		}

		post.Attachment, err = post.Attachment[0].GetAttachment()
		if err != nil {
			return nColl, util.MakeError(err, "GetCollectionTypeLimit")
		}

		post.Preview, err = post.Preview.GetPreview()
		if err != nil {
			return nColl, util.MakeError(err, "GetCollectionTypeLimit")
		}

		result = append(result, post)
	}

	nColl.OrderedItems = result

	return nColl, nil
}

func (actor Actor) GetFollower() ([]ObjectBase, error) {
	var followerCollection []ObjectBase

	query := `select follower from follower where id=$1`
	rows, err := config.DB.Query(query, actor.Id)

	if err != nil {
		return followerCollection, util.MakeError(err, "GetFollow")
	}

	defer rows.Close()
	for rows.Next() {
		var obj ObjectBase

		if err := rows.Scan(&obj.Id); err != nil {
			return followerCollection, util.MakeError(err, "GetFollow")
		}

		followerCollection = append(followerCollection, obj)
	}

	return followerCollection, nil
}

func (actor Actor) GetFollowing() ([]ObjectBase, error) {
	var followingCollection []ObjectBase

	query := `select following from following where id=$1`
	rows, err := config.DB.Query(query, actor.Id)

	if err != nil {
		return followingCollection, util.MakeError(err, "GetFollowing")
	}

	defer rows.Close()
	for rows.Next() {
		var obj ObjectBase

		if err := rows.Scan(&obj.Id); err != nil {
			return followingCollection, util.MakeError(err, "GetFollowing")
		}

		followingCollection = append(followingCollection, obj)
	}

	return followingCollection, nil
}

func (actor Actor) GetFollowFromName(name string) ([]string, error) {
	var followingActors []string

	activity := Activity{Id: actor.Following}
	follow, err := activity.GetCollection()
	if err != nil {
		return followingActors, util.MakeError(err, "GetFollowFromName")
	}

	re := regexp.MustCompile("\\w+?$")

	for _, e := range follow.Entries() {
		if re.FindString(e.Id) == name {
			followingActors = append(followingActors, e.Id)
		}
	}

	return followingActors, nil
}

func (actor Actor) GetFollowingTotal() (int, error) {
	var following int

	query := `select count(following) from following where id=$1`
	if err := config.DB.QueryRow(query, actor.Id).Scan(&following); err != nil {
		return following, util.MakeError(err, "GetFollowingTotal")
	}

	return following, nil
}

func (actor Actor) GetFollowersTotal() (int, error) {
	var followers int

	query := `select count(follower) from follower where id=$1`
	if err := config.DB.QueryRow(query, actor.Id).Scan(&followers); err != nil {
		return followers, util.MakeError(err, "GetFollowersTotal")
	}

	return followers, nil
}

func (actor Actor) GetFollowersResp(ctx *fiber.Ctx) error {
	items, err := actor.GetFollower()
	if err != nil {
		return util.MakeError(err, "GetFollowersResp")
	}

	followerIDs := make([]string, 0, len(items))
	for _, follower := range items {
		if follower.Id != "" {
			followerIDs = append(followerIDs, follower.Id)
		}
	}

	total, err := actor.GetFollowersTotal()
	if err != nil {
		total = len(followerIDs)
	}

	doc := StandardSocialCollectionDocument(actor.Followers, followerIDs, total, collectionPageRequested(ctx))

	return writeCollectionResponse(ctx, doc, "GetFollowersResp")
}

// GetMembersResp serves the FEP-1b12 members collection of a group actor.
func (actor Actor) GetMembersResp(ctx *fiber.Ctx) error {
	ids, err := actor.GetFollower()
	if err != nil {
		return util.MakeError(err, "GetMembersResp")
	}

	memberIDs := make([]string, 0, len(ids))
	for _, member := range ids {
		if member.Id != "" {
			memberIDs = append(memberIDs, member.Id)
		}
	}

	total, err := actor.GetFollowersTotal()
	if err != nil {
		total = len(memberIDs)
	}

	doc := StandardMembersCollection(actor, memberIDs, total, collectionPageRequested(ctx))

	return writeCollectionResponse(ctx, doc, "GetMembersResp")
}

func (actor Actor) GetFollowingResp(ctx *fiber.Ctx) error {
	items, err := actor.GetFollowing()
	if err != nil {
		return util.MakeError(err, "GetFollowingResp")
	}

	followingIDs := make([]string, 0, len(items))
	for _, following := range items {
		if following.Id != "" {
			followingIDs = append(followingIDs, following.Id)
		}
	}

	total, err := actor.GetFollowingTotal()
	if err != nil {
		total = len(followingIDs)
	}

	doc := StandardSocialCollectionDocument(actor.Following, followingIDs, total, collectionPageRequested(ctx))

	return writeCollectionResponse(ctx, doc, "GetFollowingResp")
}

func (actor Actor) GetImgTotal() (int, error) {
	var count int

	query := `select count(attachment) from activitystream where actor=$1 and id in (select id from replies where inreplyto='' and type='Note' )`
	if err := config.DB.QueryRow(query, actor.Id).Scan(&count); err != nil {
		return count, util.MakeError(err, "GetImgTotal")
	}

	return count, nil
}

func (actor Actor) GetInfoResp(ctx *fiber.Ctx) error {
	if actor.Endpoints == nil {
		actor.Endpoints = &ActorEndpoint{SharedInbox: config.Domain + "/inbox"}
	}

	enc, err := json.MarshalIndent(StandardActorDocument(actor), "", "\t")
	if err != nil {
		return util.MakeError(err, "GetInfoResp")
	}

	ctx.Response().Header.Set("Content-Type", "application/ld+json; profile=\"https://www.w3.org/ns/activitystreams\"")
	_, err = ctx.Write(enc)

	return util.MakeError(err, "GetInfoResp")
}

func (actor Actor) GetPostTotal() (int, error) {
	var count int

	query := `select count(id) from activitystream where actor=$1 and id in (select id from replies where inreplyto='' and type='Note')`
	if err := config.DB.QueryRow(query, actor.Id).Scan(&count); err != nil {
		return count, util.MakeError(err, "GetPostTotal")
	}

	return count, nil
}

func (actor Actor) OutboxDocument(page bool) (map[string]interface{}, error) {
	c, err := actor.GetCollection()
	if err != nil {
		return nil, util.MakeError(err, "OutboxDocument")
	}

	ids := make([]string, 0, len(c.OrderedItems))

	for _, post := range c.OrderedItems {
		if post.Id != "" {
			ids = append(ids, post.Id)
		}
	}

	total, err := actor.GetPostTotal()
	if err != nil {
		total = len(ids)
	}

	return StandardOutboxCollection(actor, ids, total, page), nil
}

func (actor Actor) GetOutbox(ctx *fiber.Ctx) error {
	doc, err := actor.OutboxDocument(collectionPageRequested(ctx))
	if err != nil {
		return util.MakeError(err, "GetOutbox")
	}

	return writeCollectionResponse(ctx, doc, "GetOutbox")
}

func collectionPageRequested(ctx *fiber.Ctx) bool {
	return ctx != nil && strings.EqualFold(ctx.Query("page"), "true")
}

func writeCollectionResponse(ctx *fiber.Ctx, doc map[string]interface{}, fn string) error {
	enc, err := json.MarshalIndent(doc, "", "\t")
	if err != nil {
		return util.MakeError(err, fn)
	}

	ctx.Response().Header.Set("Content-Type", config.ActivityStreams)
	_, err = ctx.Write(enc)

	return util.MakeError(err, fn)
}

func (actor Actor) GetRecentPosts() ([]ObjectBase, error) {
	var collection []ObjectBase

	query := `select id, actor, content, published, attachment from activitystream where actor=$1 and type='Note' union select id, actor, content, published, attachment from cacheactivitystream where actor in (select follower from follower where id=$1) and type='Note' order by published desc limit 20`
	rows, err := config.DB.Query(query, actor.Id)

	if err != nil {
		return collection, util.MakeError(err, "GetRecentPosts")
	}

	defer rows.Close()
	for rows.Next() {
		var nObj ObjectBase
		var attachment ObjectBase

		err := rows.Scan(&nObj.Id, &nObj.Actor, &nObj.Content, &nObj.Published, &attachment.Id)

		if err != nil {
			return collection, util.MakeError(err, "GetRecentPosts")
		}

		isOP, _ := nObj.CheckIfOP()

		nObj.Attachment, _ = attachment.GetAttachment()

		if !isOP {
			var reply ObjectBase
			reply.Id = nObj.Id
			nObj.InReplyTo = append(nObj.InReplyTo, reply)
		}

		collection = append(collection, nObj)
	}

	return collection, nil
}

func (actor Actor) GetReported() ([]ObjectBase, error) {
	var nObj []ObjectBase

	query := `select id, count, reason from reported where board=$1`
	rows, err := config.DB.Query(query, actor.Id)

	if err != nil {
		return nObj, util.MakeError(err, "GetReported")
	}

	defer rows.Close()
	for rows.Next() {
		var obj ObjectBase

		err := rows.Scan(&obj.Id, &obj.Size, &obj.Content)

		if err != nil {
			return nObj, util.MakeError(err, "GetReported")
		}

		nObj = append(nObj, obj)
	}

	return nObj, nil
}

func (actor Actor) GetReportedTotal() (int, error) {
	var count int

	query := `select count(id) from reported where board=$1`
	if err := config.DB.QueryRow(query, actor.Id).Scan(&count); err != nil {
		return 0, util.MakeError(err, "GetReportedTotal")
	}

	return count, nil
}

func (actor Actor) HasValidation(ctx *fiber.Ctx) bool {
	id, _ := util.GetPasswordFromSession(ctx)

	if id == "" || (id != actor.Id && id != config.Domain) {
		return false
	}

	return true
}

func (actor Actor) IsAlreadyFollowing(follow string) (bool, error) {
	followers, err := actor.GetFollowing()

	if err != nil {
		return false, util.MakeError(err, "IsAlreadyFollowing")
	}

	for _, e := range followers {
		if e.Id == follow {
			return true, nil
		}
	}

	return false, nil
}

func (actor Actor) IsAlreadyFollower(follow string) (bool, error) {
	followers, err := actor.GetFollower()

	if err != nil {
		return false, util.MakeError(err, "IsAlreadyFollower")
	}

	for _, e := range followers {
		if e.Id == follow {
			return true, nil
		}
	}

	return false, nil
}

func (actor Actor) IsLocal() (bool, error) {
	actor, _ = GetActorFromDB(actor.Id)
	return actor.Id != "", nil
}

func (actor Actor) IsValid() (Actor, bool, error) {
	actor, err := FingerActor(actor.Id)
	return actor, actor.Id != "", util.MakeError(err, "IsValid")
}

func (actor Actor) ReportedResp(ctx *fiber.Ctx) error {
	var err error

	auth := ctx.Get("Authorization")
	verification := strings.Split(auth, " ")

	if len(verification) < 2 {
		ctx.Response().Header.SetStatusCode(http.StatusBadRequest)
		_, err := ctx.Write([]byte(""))
		return util.MakeError(err, "GetReported")
	}

	if hasAuth, _ := util.HasAuth(verification[1], actor.Id); !hasAuth {
		ctx.Response().Header.SetStatusCode(http.StatusBadRequest)
		_, err := ctx.Write([]byte(""))
		return util.MakeError(err, "GetReported")
	}

	actor, err = GetActorFromDB(actor.Id)

	if err != nil {
		return util.MakeError(err, "GetReported")
	}

	var following Collection

	following.AtContext.Context = "https://www.w3.org/ns/activitystreams"
	following.Type = "Collection"
	following.TotalItems, err = actor.GetReportedTotal()

	if err != nil {
		return util.MakeError(err, "GetReported")
	}

	following.Items, err = actor.GetReported()

	if err != nil {
		return util.MakeError(err, "GetReported")
	}

	enc, err := json.MarshalIndent(following, "", "\t")

	if err != nil {
		return util.MakeError(err, "GetReported")
	}

	ctx.Response().Header.Set("Content-Type", config.ActivityStreams)
	_, err = ctx.Write(enc)

	return util.MakeError(err, "GetReported")
}

func (actor Actor) SetAutoSubscribe() error {
	current, err := actor.GetAutoSubscribe()

	if err != nil {
		return util.MakeError(err, "SetAutoSubscribe")
	}

	query := `update actor set autosubscribe=$1 where id=$2`
	_, err = config.DB.Exec(query, !current, actor.Id)

	return util.MakeError(err, "SetAutoSubscribe")
}

func (actor Actor) SendActorUpdate() error {
	if config.DB == nil {
		return nil
	}

	nActor, err := GetActorFromDB(actor.Id)

	if err != nil || nActor.Id == "" {
		return util.MakeError(err, "SendActorUpdate")
	}

	followers, err := nActor.GetFollower()

	if err != nil {
		return util.MakeError(err, "SendActorUpdate")
	}

	var to []string

	for _, e := range followers {
		if e.Id == "" || e.Id == nActor.Id || IsNonActorAddress(e.Id) {
			continue
		}

		to = append(to, e.Id)
	}

	if len(to) == 0 {
		return nil
	}

	activity := Activity{}
	activity.AtContext.Context = "https://www.w3.org/ns/activitystreams"
	activity.Type = "Update"
	activity.Id = RandomActivityID(nActor.Id)
	activity.Actor = &nActor
	activity.To = to
	activity.Published = time.Now().UTC()
	activity.Object = ObjectBase{
		Type:    nActor.Type,
		Id:      nActor.Id,
		Name:    nActor.Name,
		Summary: nActor.Summary,
	}

	return activity.MakeRequestInbox()
}

func (actor Actor) SendToFollowers(activity Activity) error {
	followers, err := actor.GetFollower()

	if err != nil {
		return util.MakeError(err, "SendToFollowers")
	}

	var cc []string
	var standard []string

	for _, e := range followers {
		var isTo = false

		for _, k := range activity.To {
			if e.Id != k {
				isTo = true
			}
		}

		if !isTo {
			if UseStandardFormat(e.Id) {
				standard = append(standard, e.Id)
			} else {
				cc = append(cc, e.Id)
			}
		}
	}

	if len(cc) > 0 {
		relayed := activity
		relayed.To = make([]string, 0)
		relayed.Cc = cc

		if err := relayed.MakeRequestInbox(); err != nil {
			return util.MakeError(err, "SendToFollowers")
		}
	}

	// FEP-1b12: standard servers receive the group rebroadcast as an
	// Announce of the original post instead of a re-delivered Create.
	if len(standard) > 0 && activity.Object.Id != "" {
		announce := StandardAnnounce(actor, activity.Object.Id, standard)

		if err := announce.MakeRequestInbox(); err != nil {
			return util.MakeError(err, "SendToFollowers")
		}
	}

	return nil
}

func (actor Actor) UnArchiveLast() error {
	col, err := actor.GetCollectionTypeLimit("Archive", 1)

	if err != nil {
		return util.MakeError(err, "UnArchiveLast")
	}

	for _, e := range col.OrderedItems {
		for _, k := range e.Replies.OrderedItems {
			if err := k.UpdateType("Note"); err != nil {
				return util.MakeError(err, "UnArchiveLast")
			}
		}

		if err := e.UpdateType("Note"); err != nil {
			return util.MakeError(err, "UnArchiveLast")
		}
	}

	return nil
}

func (actor Actor) Verify(signature string, verify string) error {
	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil {
		return util.MakeError(err, "Verify")
	}

	if actor.PublicKey.PublicKeyPem == "" {
		_actor, err := FingerActor(actor.Id)

		if err != nil {
			return util.MakeError(err, "Verify")
		}

		actor = _actor
	}

	if actor.PublicKey.PublicKeyPem == "" {
		return util.MakeError(errors.New("missing public key"), "Verify")
	}

	block, _ := pem.Decode([]byte(actor.PublicKey.PublicKeyPem))
	if block == nil {
		return util.MakeError(errors.New("invalid public key PEM"), "Verify")
	}

	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return util.MakeError(err, "Verify")
	}

	rsaPub, ok := pub.(*rsa.PublicKey)
	if !ok {
		return util.MakeError(errors.New("public key is not RSA"), "Verify")
	}

	hashed := sha256.New()
	hashed.Write([]byte(verify))

	return rsa.VerifyPKCS1v15(rsaPub, crypto.SHA256, hashed.Sum(nil), sig)
}

func keyBelongsToActor(actor Actor, keyID string) bool {
	if keyID == "" || actor.Id == "" {
		return false
	}

	if actor.PublicKey.Id != "" && actor.PublicKey.Id == keyID {
		return true
	}

	return strings.HasPrefix(keyID, actor.Id+"#")
}

func (actor Actor) resolveTrustedActor() (Actor, error) {
	if actor.Id == "" {
		return Actor{}, errors.New("empty actor id")
	}

	if local, err := GetActorFromDB(actor.Id); err == nil && local.Id != "" {
		return local, nil
	}

	if remote, err := GetActor(actor.Id); err == nil && remote.Id != "" && remote.IsActorDocument() {
		return remote, nil
	}

	if remote, err := FingerActor(actor.Id); err == nil && remote.Id != "" && remote.IsActorDocument() {
		return remote, nil
	}

	if local, _ := actor.IsLocal(); local && actor.PublicKey.PublicKeyPem != "" {
		return actor, nil
	}

	return Actor{}, errors.New("cannot resolve signing actor")
}

func (actor Actor) VerifyHeaderSignature(ctx *fiber.Ctx) bool {
	_, ok := actor.VerifyHeaderSignatureResolved(ctx)
	return ok
}

func (actor Actor) VerifyHeaderSignatureResolved(ctx *fiber.Ctx) (Actor, bool) {
	var sig string
	var path string
	var host string
	var date string
	var method string
	var digest string
	var contentLength string

	s := ParseHeaderSignature(ctx.Get("Signature"))
	if s.KeyId == "" || s.Signature == "" {
		if config.ApDebug {
			config.Log.Printf("APDEBUG verify fail: missing signature keyId or signature")
		}
		return Actor{}, false
	}

	trusted, err := actor.resolveTrustedActor()
	if err != nil {
		if config.ApDebug {
			config.Log.Printf("APDEBUG verify fail: cannot resolve actor %q: %v", actor.Id, err)
		}
		return Actor{}, false
	}

	if !keyBelongsToActor(trusted, s.KeyId) {
		if config.ApDebug {
			config.Log.Printf("APDEBUG verify fail: keyId %q does not belong to %q/%q", s.KeyId, trusted.Id, trusted.PublicKey.Id)
		}
		return Actor{}, false
	}

	for i, e := range s.Headers {
		var nl string
		if i < len(s.Headers)-1 {
			nl = "\n"
		}

		switch e {
		case "(request-target)":
			method = strings.ToLower(ctx.Method())
			path = ctx.Path()
			sig += "(request-target): " + method + " " + path + "" + nl
			break
		case "host":
			host = ctx.Hostname()
			sig += "host: " + host + "" + nl
			break
		case "date":
			date = ctx.Get("date")
			sig += "date: " + date + "" + nl
			break
		case "digest":
			digest = ctx.Get("digest")
			sig += "digest: " + digest + "" + nl
			break
		case "content-length":
			contentLength = ctx.Get("content-length")
			sig += "content-length: " + contentLength + "" + nl
			break
		}
	}

	t, _ := time.Parse(time.RFC1123, date)

	if time.Now().UTC().Sub(t).Seconds() > 75 {
		if config.ApDebug {
			config.Log.Printf("APDEBUG verify fail: date skew for %q", date)
		}
		return Actor{}, false
	}

	if digest != "" {
		expected := "SHA-256=" + DigestBody(ctx.Body())
		if !strings.EqualFold(strings.TrimSpace(digest), expected) {
			if config.ApDebug {
				config.Log.Printf("APDEBUG verify fail: digest %q != %q", digest, expected)
			}
			return Actor{}, false
		}
	}

	if trusted.Verify(s.Signature, sig) != nil {
		if config.ApDebug {
			config.Log.Printf("APDEBUG verify fail: signature invalid for actor %q sigstring %q", trusted.Id, sig)
		}
		return Actor{}, false
	}

	return trusted, true
}

func (actor Actor) WriteCache() error {
	actor, err := FingerActor(actor.Id)

	if err != nil {
		return util.MakeError(err, "WriteCache")
	}

	reqActivity := Activity{Id: actor.Outbox}
	collection, err := reqActivity.GetCollection()

	if err != nil {
		return util.MakeError(err, "WriteCache")
	}

	for _, e := range collection.OrderedItems {
		// Empty boards serialize a placeholder entry; caching it would insert
		// an all-null row.
		if e.Id == "" {
			continue
		}

		if _, err := e.WriteCache(); err != nil {
			return util.MakeError(err, "WriteCache")
		}
	}

	return nil
}

func (actor Actor) MakeFollowActivity(follow string) (Activity, error) {
	var followActivity Activity
	var err error

	followActivity.AtContext.Context = "https://www.w3.org/ns/activitystreams"
	followActivity.Type = "Follow"
	followActivity.Id = RandomActivityID(actor.Id)

	var obj ObjectBase
	var nactor Actor

	if actor.Id == config.Domain {
		nactor, err = GetActorFromDB(actor.Id)
	} else {
		nactor, err = FingerActor(actor.Id)
	}

	if err != nil {
		return followActivity, util.MakeError(err, "MakeFollowActivity")
	}

	followActivity.Actor = &nactor
	followActivity.Object = obj

	followActivity.Object.Actor = follow
	followActivity.To = append(followActivity.To, follow)

	return followActivity, nil
}

func (actor Actor) WantToServePage(page int) (Collection, error) {
	var collection Collection
	var err error

	if page > config.PostCountPerPage && actor.Name != "overboard" {
		return collection, errors.New("above page limit")
	}

	if collection, err = actor.GetCollectionPage(page); err != nil {
		return collection, util.MakeError(err, "WantToServePage")
	}

	collection.Actor = actor

	return collection, nil
}

func (actor Actor) CreateVerification(verify util.Verify) error {
	var err error

	if verify.Code, err = util.CreateKey(50); err != nil {
		return util.MakeError(err, "CreateVerification")
	}

	if err := verify.Create(); err != nil {
		return util.MakeError(err, "CreateVerification")
	}

	verify.Board = actor.Id
	verify.Identifier = verify.Type

	if err := verify.CreateBoardMod(); err != nil {
		return util.MakeError(err, "CreateVerification")
	}

	return nil
}

func (actor Actor) DeleteVerification(verify util.Verify) error {
	query := `delete from boardaccess where code=$1`
	if _, err := config.DB.Exec(query, verify.Code); err != nil {
		return util.MakeError(err, "DeleteVerification")
	}

	var code string
	query = `select verificationcode from crossverification where code=$1`
	if err := config.DB.QueryRow(query, verify.Code).Scan(&code); err != nil {
		return util.MakeError(err, "DeleteVerification")
	}

	query = `delete from crossverification where code=$1`
	if _, err := config.DB.Exec(query, verify.Code); err != nil {
		return util.MakeError(err, "DeleteVerification")
	}

	query = `delete from verification where code=$1`
	if _, err := config.DB.Exec(query, code); err != nil {
		return util.MakeError(err, "DeleteVerification")
	}

	return nil
}

func (actor Actor) GetJanitors() ([]util.Verify, error) {
	var list []util.Verify

	query := `select identifier, code, board, type, label from boardaccess where board=$1 and type='janitor'`
	rows, err := config.DB.Query(query, actor.Id)

	if err != nil {
		return list, util.MakeError(err, "GetJanitors")
	}

	defer rows.Close()
	for rows.Next() {
		var verify util.Verify

		rows.Scan(&verify.Identifier, &verify.Code, &verify.Board, &verify.Type, &verify.Label)

		list = append(list, verify)
	}

	return list, nil
}

func (actor Actor) ProcessInboxCreate(activity Activity) error {
	if local, _ := actor.IsLocal(); local {
		if local, _ := activity.Actor.IsLocal(); !local {
			// Standard implementations address the audience with
			// #Public and collection IRIs; only real local actors can
			// process a Create.
			if IsNonActorAddress(actor.Id) {
				return nil
			}

			// An embedded object that carries its own payload proves
			// existence; standard servers serve a bare Note at the
			// object IRI, so the legacy thread-collection re-fetch
			// would wrongly reject it.
			embedded := activity.Object.Id != "" &&
				(activity.Object.Content != "" || len(activity.Object.ContentHTML) > 0 ||
					activity.Object.Name != "" || len(activity.Object.Attachment) > 0)

			if !embedded {
				reqActivity := Activity{Id: activity.Object.Id}
				col, err := reqActivity.GetCollection()
				if err != nil {
					return util.MakeError(err, "ActorInbox")
				}

				if len(col.OrderedItems) < 1 {
					return util.MakeError(errors.New("Object does not exist"), "ActorInbox")
				}
			}

			if config.ApDebug {
				config.Log.Printf("APDEBUG create: actor=%s obj=%s poster=%q embedded=%v",
					actor.Id, activity.Object.Id, activity.Object.AttributedTo, embedded)
			}

			if len(activity.Object.InReplyTo) > 0 {
				if locked, _ := activity.Object.InReplyTo[0].IsLocked(); locked {
					return util.MakeError(errors.New("Object locked"), "ActorInbox")
				}
			}

			// Standard servers (Mitra, Mastodon, Pleroma) keep the social
			// graph private, so the poster's followers collection is always
			// empty and the legacy "board follows the poster" gate can
			// never pass. A Create delivered to this inbox and addressed
			// to the board is itself the intent to publish here.
			standard := UseStandardFormat(activity.Actor.Id)

			if standard {
				if config.ApDebug {
					config.Log.Printf("APDEBUG create: standard peer %s, caching without follower check", activity.Actor.Id)
				}
			} else if wantToCache, err := activity.Object.WantToCache(actor); !wantToCache {
				if config.ApDebug {
					config.Log.Printf("APDEBUG create: not caching %s for %s: %v", activity.Object.Id, actor.Id, err)
				}

				return util.MakeError(err, "ActorInbox")
			}

			if col, _ := activity.Object.GetCollectionLocal(); len(col.OrderedItems) != 0 {
				return nil
			}

			// The board feed selects cached rows by the receiving board's
			// IRI, not the poster (the board does not follow standard peers).
			// Mastodon notes omit "actor" so the legacy guard below already
			// attributes them to the board, but Pleroma/litepub notes carry
			// the poster's IRI; without forcing it here the row is keyed to
			// the remote actor and the catalog filter drops it, so the post
			// never appears on the board. The poster stays in attributedTo,
			// which is what readers actually see. Legacy fchan objects keep
			// their poster actor (the board follows them).
			if standard || activity.Object.Actor == "" {
				activity.Object.Actor = actor.Id
			}

			// Mastodon and Mitra deliver HTML; the board stores and renders plain
			// text with its own markup, so storing the markup verbatim printed
			// "<p>...</p>" and h-card spans to the reader.
			activity.Object.Content = StandardContentToText(activity.Object.Content)

			// A standard peer answers the exact note it saw, which is often a
			// mid-thread reply. Stored against that non-root parent the answer
			// falls out of GetReplies(OP) and renders nowhere, so a reader sees
			// only a >> backlink and no post. Re-anchor it to the thread root and
			// keep the real parent as a >> reference, the way the board already
			// stores a local reply-to-reply (the form always threads to the OP).
			if len(activity.Object.InReplyTo) > 0 && activity.Object.InReplyTo[0].Id != "" {
				parent := activity.Object.InReplyTo[0].Id

				if root := (ObjectBase{Id: parent}).GetThreadRoot(); root != "" && root != parent {
					activity.Object.Content = ">>" + parent + "\n" + activity.Object.Content
					activity.Object.InReplyTo[0].Id = root
				} else if root == "" && !strings.Contains(activity.Object.Content, ">>"+parent) {
					// An answer to a note the board never stored is an interaction
					// with that remote thread, not a post authored on this board.
					// Keep the real parent and surface the foreign quote explicitly;
					// this is what makes it visible in the mentions view without
					// falsely promoting it to a board thread.
					activity.Object.Content = ">>" + parent + "\n" + activity.Object.Content
				}
			}

			if _, err := activity.Object.WriteCache(); err != nil {
				return util.MakeError(err, "ActorInbox")
			}

			if config.ApDebug {
				parent := ""

				if len(activity.Object.InReplyTo) > 0 {
					parent = activity.Object.InReplyTo[0].Id
				}

				config.Log.Printf("APDEBUG create: cached %s inreplyto=%q actor=%s",
					activity.Object.Id, parent, actor.Id)
			}

			if err := actor.ArchivePosts(); err != nil {
				return util.MakeError(err, "ActorInbox")
			}

			activity.Object.Actor = actor.Id

			go func(obj ObjectBase) {
				err := obj.SendEmailNotify()

				if err != nil {
					config.Log.Println(err)
				}
			}(activity.Object)
		}
	}

	return nil
}

func (actor Actor) GetStickies() (Collection, error) {
	var nColl Collection
	var result []ObjectBase

	query := `
select count
(x.id) over(), x.id, x.name, x.alias, x.content, x.type, x.published, x.updated, x.attributedto, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive
	from
	 (select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream
		where actor=$1 and id in (select id from replies where inreplyto='') and type='Note' and id in (select activity_id from sticky where actor_id=$1)
	union
		select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream
		where actor in (select following from following where id=$1) and id in (select id from replies where inreplyto='') and type='Note' and id in (select activity_id from sticky where actor_id=$1)
	union
		select id, name, alias, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where actor in (select following from following where id=$1)
		and id in (select id from replies where inreplyto='') and type='Note' and id in (select activity_id from sticky where actor_id=$1)
) as x order by x.updated desc limit 15`

	rows, err := config.DB.Query(query, actor.Id)

	if err != nil {
		return nColl, util.MakeError(err, "GetStickies")
	}

	var count int
	defer rows.Close()
	for rows.Next() {
		var post ObjectBase
		var actor Actor

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		err = rows.Scan(&count, &post.Id, &post.Name, &post.Alias, &post.Content, &post.Type, &post.Published, &post.Updated, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive)

		if err != nil {
			return nColl, util.MakeError(err, "GetStickies")
		}

		post.Sticky = true
		post.Locked, _ = post.IsLocked()
		post.Actor = actor.Id

		var postCnt int
		var imgCnt int
		post.Replies, postCnt, imgCnt, _ = post.GetRepliesLimit(5)

		post.Replies.TotalItems = postCnt
		post.Replies.TotalImgs = imgCnt

		post.Attachment, _ = post.Attachment[0].GetAttachment()

		post.Preview, _ = post.Preview.GetPreview()

		result = append(result, post)
	}

	nColl.TotalItems = count
	nColl.OrderedItems = result

	return nColl, nil
}

func (actor Actor) GetRecentThreads() (Collection, error) {
	//TODO: Convert ID and Board to local
	var nColl Collection
	var result []ObjectBase

	var err error
	var rows *sql.Rows

	// Selects 6 most recently created local/remote threads
	// Will exclude "hidden" boards when main actor used (only display local boards followed by main actor, and remote boards where the local actor is followed by the main actor)
	query := `select x.id, x.name, x.content, x.type, x.published, x.updated, x.attributedto, x.attachment, x.preview, x.actor, x.tripcode, x.sensitive from (select id, name, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from activitystream where actor in (select following from following where id='https://usagi.reisen') and id in (select id from replies where inreplyto='') and type='Note' and id not in (select activity_id from sticky where actor_id=$1) union select id, name, content, type, published, updated, attributedto, attachment, preview, actor, tripcode, sensitive from cacheactivitystream where actor in (select following from following where id in (select following from following where id=$1)) and id in (select id from replies where inreplyto='') and type='Note' and id not in (select activity_id from sticky where actor_id=$1)) as x order by x.published desc limit 6`

	if rows, err = config.DB.Query(query, actor.Id); err != nil {
		return nColl, util.MakeError(err, "GetRecentThreads")
	}

	defer rows.Close()
	for rows.Next() {
		var post ObjectBase
		var actor Actor

		var attch ObjectBase
		post.Attachment = append(post.Attachment, attch)

		var prev NestedObjectBase
		post.Preview = &prev

		err = rows.Scan(&post.Id, &post.Name, &post.Content, &post.Type, &post.Published, &post.Updated, &post.AttributedTo, &post.Attachment[0].Id, &post.Preview.Id, &actor.Id, &post.TripCode, &post.Sensitive)

		if err != nil {
			return nColl, util.MakeError(err, "GetRecentThreads")
		}

		post.Locked, _ = post.IsLocked()
		post.Actor = actor.Id

		var replies CollectionBase

		post.Replies = replies

		post.Replies.TotalItems, post.Replies.TotalImgs, err = post.GetRepliesCount()

		if err != nil {
			return nColl, util.MakeError(err, "GetRecentThreads")
		}

		post.Attachment, err = post.Attachment[0].GetAttachment()

		if err != nil {
			return nColl, util.MakeError(err, "GetRecentThreads")
		}

		post.Preview, err = post.Preview.GetPreview()

		if err != nil {
			return nColl, util.MakeError(err, "GetRecentThreads")
		}

		result = append(result, post)
	}

	nColl.AtContext.Context = "https://www.w3.org/ns/activitystreams"

	nColl.OrderedItems = result

	return nColl, nil
}
