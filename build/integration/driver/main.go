package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io/ioutil"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/FChannel0/FChannel-Server/activitypub"
	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/db"
	"github.com/FChannel0/FChannel-Server/post"
	"github.com/FChannel0/FChannel-Server/util"
)

func main() {
	cmd := flag.String("cmd", "follow", "follow|post|quote|form|announce|unannounce|grouprepost|undorepost|mention|actorupdate")
	me := flag.String("me", "", "local board name")
	target := flag.String("target", "", "remote actor id (follow) / note id (announce, unannounce, grouprepost, undorepost)")
	to := flag.String("to", "", "comma separated recipients (announce) / group IRI (grouprepost, undorepost)")
	attach := flag.String("attach", "", "media href to attach to a post")
	summary := flag.String("summary", "", "actor summary for actorupdate")
	flag.Parse()

	if *me == "" {
		log.Fatal("missing -me")
	}

	if err := db.Connect(); err != nil {
		log.Fatal(err)
	}

	actor, err := activitypub.GetActorByNameFromDB(*me)
	if err != nil || actor.Id == "" {
		log.Fatalf("no local board %q: %v", *me, err)
	}

	switch *cmd {
	case "follow":
		if *target == "" {
			log.Fatal("missing -target")
		}

		act, err := actor.MakeFollowActivity(*target)
		if err != nil {
			log.Fatal(err)
		}

		if err := act.MakeRequestInbox(); err != nil {
			log.Fatal(err)
		}

		log.Println("follow sent:", actor.Id, "->", *target, "id:", act.Id)

	case "post":
		note := activitypub.ObjectBase{}
		note.Type = "Note"
		note.Id = actor.Id + "/" + fmt.Sprint(time.Now().Unix())
		note.Actor = actor.Id
		note.AttributedTo = "integration-driver"
		note.Name = "integration thread"
		note.Content = "integration federation test"
		note.Published = time.Now().UTC()
		// Root board posts carry no explicit audience; the delivery layer
		// must add #Public on the object itself for strict importers.
		note.Cc = []string{actor.Id + "/followers"}
		note.Updated = note.Published
		note.Preview = &activitypub.NestedObjectBase{}

		if *attach != "" {
			note.Attachment = []activitypub.ObjectBase{
				{
					Type:      "Document",
					Name:      "jbo.jpg",
					Href:      *attach,
					MediaType: "image/jpeg",
					Size:      43911,
				},
			}
		}

		note.WriteWithAttachment(activitypub.ObjectBase{})

		if err := note.WriteReply(); err != nil {
			log.Fatalf("FAIL: WriteReply: %v", err)
		}

		// Mirror the live post pipeline (route/util.go): CreateActivity ->
		// AddFollowersTo -> MakeRequestInboxWithLegacy, so the test exercises
		// the real delivery path while still checking the stable standard
		// audience sent to standard peers.
		stable, err := note.CreateActivity("Create")
		if err != nil {
			log.Fatal(err)
		}

		expanded, err := stable.AddFollowersTo()
		if err != nil {
			log.Fatal(err)
		}

		if err := stable.MakeRequestInboxWithLegacy(expanded); err != nil {
			log.Fatal(err)
		}

		log.Println("posted:", note.Id)

	case "quote":
		if *target == "" {
			log.Fatal("missing -target (note IRI to answer)")
		}

		// The reply form validates every >>link by dereferencing it. A bare
		// Note served at a peer object IRI used to panic the whole instance.
		reply, err := post.ParseCommentForReply(">>" + *target)
		if err != nil {
			log.Fatalf("FAIL: ParseCommentForReply(%s): %v", *target, err)
		}

		if reply != *target {
			log.Fatalf("FAIL: ParseCommentForReply resolved %q, want %q", reply, *target)
		}

		log.Println("QUOTE_OK", reply)

		author, err := activitypub.ResolveAuthor(*target)
		if err != nil {
			log.Fatalf("FAIL: author of %s: %v", *target, err)
		}

		log.Println("AUTHOR", author)

		note := activitypub.ObjectBase{}
		note.Type = "Note"
		note.Id = actor.Id + "/" + fmt.Sprint(time.Now().Unix())
		note.Actor = actor.Id
		note.AttributedTo = "integration-driver"
		note.Content = "answer to a federated note"
		note.Published = time.Now().UTC()
		note.Updated = note.Published
		// The author of the answered note is the recipient a browser would
		// have put in To; the delivery layer adds #Public and the followers.
		note.To = []string{author}
		note.Cc = []string{actor.Id + "/followers"}
		note.InReplyTo = []activitypub.ObjectBase{{Id: reply}}
		note.Preview = &activitypub.NestedObjectBase{}

		note.WriteWithAttachment(activitypub.ObjectBase{})

		if err := note.WriteReply(); err != nil {
			log.Fatalf("FAIL: WriteReply: %v", err)
		}

		stable, err := note.CreateActivity("Create")
		if err != nil {
			log.Fatal(err)
		}

		expanded, err := stable.AddFollowersTo()
		if err != nil {
			log.Fatal(err)
		}

		if err := stable.MakeRequestInboxWithLegacy(expanded); err != nil {
			log.Fatal(err)
		}

		log.Println("answered:", note.Id, "->", author)

	case "form":
		if *target == "" {
			log.Fatal("missing -target (note IRI to answer)")
		}

		// Answer a federated note the way the board form does: a form POST to the
		// actor outbox naming the note in inReplyTo and quoting it in the comment.
		// That is the path a reader takes (POST /post forwards to it), and it runs
		// ParseOutboxRequest -> post.ObjectFromForm, which used to webfinger the
		// quoted note IRI, get a 404 and abort the submission with a 500.
		captchaID, err := util.GetRandomCaptcha()
		if err != nil {
			log.Fatalf("FAIL: no captcha painted: %v", err)
		}

		captchaCode, err := util.GetCaptchaCode(captchaID)
		if err != nil {
			log.Fatalf("FAIL: captcha code for %s: %v", captchaID, err)
		}

		form := url.Values{}
		form.Set("name", "form")
		form.Set("inReplyTo", *target)
		form.Set("comment", ">>"+*target+" formreplycheck")
		form.Set("captcha", strings.TrimSuffix(strings.TrimPrefix(captchaID, "public/"), ".png")+":"+captchaCode)

		req, err := http.NewRequest("POST", actor.Outbox, strings.NewReader(form.Encode()))
		if err != nil {
			log.Fatal(err)
		}

		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			log.Fatal(err)
		}

		defer resp.Body.Close()

		body, _ := ioutil.ReadAll(resp.Body)

		if resp.StatusCode != 200 {
			log.Fatalf("FAIL: %s answered %s: %s", actor.Outbox, resp.Status, strings.TrimSpace(string(body)))
		}

		log.Println("FORM_POST_OK", actor.Outbox, "->", strings.TrimSpace(string(body)))

	case "replyform":
		// A board reader answering a federated root topic the way the UI does:
		// a real POST to /post (MakeActorPost) naming the root in inReplyTo.
		//
		// Two regressions live here. The short label util derives for a remote
		// object is "f<segment>-<id>"; Mitra/Pleroma object ids are uuids whose
		// last path segment ends with a hyphen (…-4cd0a4da0e3a), and the old
		// client shortURL aborted on such an id before binding the reply, so the
		// post silently landed under whatever thread the form remembered. The
		// board used to also reject a bare "NaN" (what a reloaded reply popup used
		// to submit) as "not a valid thread" instead of falling back to the quote
		// in the comment.
		root := config.Domain + "/" + *me + "/objects/01a2b848-003f-7851-bad1-4cd0a4da0e3a"

		seed := activitypub.ObjectBase{
			Type:         "Note",
			Id:           root,
			Actor:        actor.Id,
			AttributedTo: actor.Id,
			Content:      "root federated topic",
			Published:    time.Now().UTC(),
		}
		seed.Updated = seed.Published

		if _, err := seed.WriteCache(); err != nil {
			log.Fatalf("FAIL: seed federated root: %v", err)
		}

		if !db.IsValidThread(root) {
			log.Fatalf("FAIL: federated root %s not a valid thread", root)
		}

		postForm := func(inReplyTo, commentQuote, marker string) (int, string) {
			captchaID, err := util.GetRandomCaptcha()
			if err != nil {
				log.Fatalf("FAIL: no captcha painted: %v", err)
			}

			code, err := util.GetCaptchaCode(captchaID)
			if err != nil {
				log.Fatalf("FAIL: captcha code for %s: %v", captchaID, err)
			}

			// The board form is multipart/form-data; MakeActorPost reads the file
			// via FormFile and iterates ctx.MultipartForm(), so a url-encoded body
			// (nil multipart form) dereferences nil inside the handler.
			buf := &bytes.Buffer{}
			we := multipart.NewWriter(buf)

			fields := [][2]string{
				{"name", "replyform"},
				{"boardName", *me},
				{"sendTo", actor.Outbox},
				{"inReplyTo", inReplyTo},
				{"comment", ">>" + commentQuote + " " + marker},
				{"captchaCode", strings.TrimSuffix(strings.TrimPrefix(captchaID, "public/"), ".png")},
				{"captcha", code},
				{"returnTo", "feed"},
			}

			for _, f := range fields {
				if err := we.WriteField(f[0], f[1]); err != nil {
					log.Fatal(err)
				}
			}

			if err := we.Close(); err != nil {
				log.Fatal(err)
			}

			req, err := http.NewRequest("POST", config.Domain+"/post", buf)
			if err != nil {
				log.Fatal(err)
			}

			req.Header.Set("Content-Type", we.FormDataContentType())

			client := &http.Client{
				CheckRedirect: func(*http.Request, []*http.Request) error {
					return http.ErrUseLastResponse
				},
			}

			resp, err := client.Do(req)
			if err != nil {
				log.Fatal(err)
			}

			defer resp.Body.Close()

			body, _ := ioutil.ReadAll(resp.Body)

			return resp.StatusCode, strings.TrimSpace(string(body))
		}

		grouped := func() int {
			var n int
			if err := config.DB.QueryRow(`select count(*) from replies where inreplyto=$1 and id<>$1`, root).Scan(&n); err != nil {
				log.Fatalf("FAIL: counting replies under %s: %v", root, err)
			}

			return n
		}

		status, body := postForm(root, root, "replyformcheck")
		if status == 400 {
			log.Fatalf("FAIL: answer to federated root rejected 400: %s", body)
		}

		if status != 301 && status != 302 {
			log.Fatalf("FAIL: answer to federated root expected redirect, got %d: %s", status, body)
		}

		if grouped() < 1 {
			log.Fatalf("FAIL: reply not grouped under %s", root)
		}

		log.Println("REPLYFORM_OK", root)

		if status, body = postForm("NaN", root, "nancheck"); status == 400 {
			log.Fatalf("FAIL: NaN inReplyTo still rejected with 400: %s", body)
		} else {
			log.Println("NAN_GUARD_OK status", status)
		}

	case "nestedreply":
		// Standard peers answer the exact note they saw, which is often a
		// mid-thread reply. If the inbox stored that verbatim the answer would be
		// grouped under the reply, fall out of GetReplies(OP) and never render.
		// Drive the real import path (Actor.ProcessInboxCreate) with a Create whose
		// inReplyTo is a level-1 reply, and require it to re-anchor to the OP.
		ts := time.Now().Unix()

		op := activitypub.ObjectBase{
			Type:         "Note",
			Id:           actor.Id + "/thread-" + fmt.Sprint(ts),
			Actor:        actor.Id,
			AttributedTo: "thread starter",
			Content:      "thread root",
			Published:    time.Now().UTC(),
		}
		op.Updated = op.Published

		if _, err := op.WriteCache(); err != nil {
			log.Fatalf("FAIL: create thread OP: %v", err)
		}

		r1 := activitypub.ObjectBase{
			Type:         "Note",
			Id:           actor.Id + "/reply1-" + fmt.Sprint(ts),
			Actor:        actor.Id,
			AttributedTo: "first reply",
			Content:      "a level one reply",
			InReplyTo:    []activitypub.ObjectBase{{Id: op.Id}},
			Published:    time.Now().UTC(),
		}
		r1.Updated = r1.Published

		if _, err := r1.WriteCache(); err != nil {
			log.Fatalf("FAIL: create level-1 reply: %v", err)
		}

		nested := activitypub.ObjectBase{
			Type:         "Note",
			Id:           actor.Id + "/nested-" + fmt.Sprint(ts),
			AttributedTo: "remote answerer",
			Content:      "an answer to the level one reply",
			InReplyTo:    []activitypub.ObjectBase{{Id: r1.Id}},
			Published:    time.Now().UTC(),
		}
		nested.Updated = nested.Published

		// The board only caches a Create from a non-local actor, and the follower
		// gate is waived for standard-format peers (as it is for Mitra/Mastodon).
		// Seed the remote instance as standard so the import reaches the cache step
		// without network peer detection.
		remote := "http://nested.peer.test/users/answerer"

		if _, err := config.DB.Exec(`insert into peer(instance, software, checked) values('nested.peer.test', 'standard', NOW())
			on conflict (instance) do update set software='standard', checked=NOW()`); err != nil {
			log.Fatalf("FAIL: seed standard peer: %v", err)
		}

		activity := activitypub.Activity{
			Type:   "Create",
			Id:     nested.Id + "/activity",
			Actor:  &activitypub.Actor{Id: remote},
			Object: nested,
		}

		if err := actor.ProcessInboxCreate(activity); err != nil {
			log.Fatalf("FAIL: ProcessInboxCreate: %v", err)
		}

		var stored string
		if err := config.DB.QueryRow(`select inreplyto from replies where id=$1`, nested.Id).Scan(&stored); err != nil {
			log.Fatalf("FAIL: reply row for %s: %v", nested.Id, err)
		}

		if stored != op.Id {
			log.Fatalf("FAIL: nested reply grouped under %q, want thread root %q", stored, op.Id)
		}

		var content string
		if err := config.DB.QueryRow(`select content from cacheactivitystream where id=$1`, nested.Id).Scan(&content); err != nil {
			log.Fatalf("FAIL: cache row for %s: %v", nested.Id, err)
		}

		if !strings.HasPrefix(content, ">>"+r1.Id) {
			log.Fatalf("FAIL: nested reply lost its parent reference, content=%q", content)
		}

		var underOP int
		if err := config.DB.QueryRow(`select count(*) from replies where inreplyto=$1 and id=$2`, op.Id, nested.Id).Scan(&underOP); err != nil || underOP != 1 {
			log.Fatalf("FAIL: nested reply not a direct child of the OP: %d (%v)", underOP, err)
		}

		log.Println("NESTEDREPLY_OK", nested.Id, "re-parented", r1.Id, "->", op.Id)

	case "mention":
		// A standard peer answers a note the board has never stored. The board
		// must keep that interaction as a mention: real parent, real author, no
		// false promotion into the board's own thread feed.
		ts := fmt.Sprint(time.Now().Unix())
		foreign := "http://mention.peer.test/users/alice"
		parent := "http://mention.peer.test/posts/ghost-" + ts
		mentionID := actor.Id + "/mention-" + ts

		if _, err := config.DB.Exec(`insert into peer(instance, software, checked) values('mention.peer.test', 'standard', NOW())
			on conflict (instance) do update set software='standard', checked=NOW()`); err != nil {
			log.Fatalf("FAIL: seed standard peer: %v", err)
		}

		mention := activitypub.ObjectBase{
			Type:         "Note",
			Id:           mentionID,
			AttributedTo: foreign,
			Content:      "off board mention test",
			InReplyTo:    []activitypub.ObjectBase{{Id: parent}},
			Published:    time.Now().UTC(),
		}
		mention.Updated = mention.Published

		activity := activitypub.Activity{
			Type:   "Create",
			Id:     mentionID + "/activity",
			Actor:  &activitypub.Actor{Id: foreign},
			Object: mention,
		}

		if !activitypub.IsOffBoardInteraction(mention) {
			log.Fatalf("FAIL: mention with foreign parent %q was not detected as off-board", parent)
		}

		if err := actor.ProcessInboxCreate(activity); err != nil {
			log.Fatalf("FAIL: ProcessInboxCreate: %v", err)
		}

		var storedParent string
		if err := config.DB.QueryRow(`select inreplyto from replies where id=$1`, mentionID).Scan(&storedParent); err != nil {
			log.Fatalf("FAIL: reply row for %s: %v", mentionID, err)
		}

		if storedParent != parent {
			log.Fatalf("FAIL: mention re-parented to %q, want foreign parent %q", storedParent, parent)
		}

		if root := (activitypub.ObjectBase{Id: parent}).GetThreadRoot(); root != "" {
			log.Fatalf("FAIL: foreign parent %q unexpectedly resolved to local thread root %q", parent, root)
		}

		var content, attributedTo string
		if err := config.DB.QueryRow(`select content, attributedto from cacheactivitystream where id=$1`, mentionID).Scan(&content, &attributedTo); err != nil {
			log.Fatalf("FAIL: cache row for %s: %v", mentionID, err)
		}

		if !strings.HasPrefix(content, ">>"+parent) {
			log.Fatalf("FAIL: mention lost its foreign backlink, content=%q", content)
		}

		if attributedTo != foreign {
			log.Fatalf("FAIL: mention attributedTo=%q, want %q", attributedTo, foreign)
		}

		feed, err := actor.GetCollectionPage(0)
		if err != nil {
			log.Fatalf("FAIL: board feed: %v", err)
		}

		for _, item := range feed.OrderedItems {
			if item.Id == mentionID {
				log.Fatalf("FAIL: mention %s leaked into board feed", mentionID)
			}
		}

		req, err := http.NewRequest("GET", actor.Id+"/mentions", nil)
		if err != nil {
			log.Fatal(err)
		}

		req.Header.Set("Accept", config.ActivityStreams)

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			log.Fatal(err)
		}

		defer resp.Body.Close()

		body, _ := ioutil.ReadAll(resp.Body)

		if resp.StatusCode != 200 {
			log.Fatalf("FAIL: AP mentions %s: %s", actor.Id+"/mentions", resp.Status)
		}

		var collection activitypub.Collection
		if err := json.Unmarshal(body, &collection); err != nil {
			log.Fatalf("FAIL: decode mentions collection %s: %v", string(body), err)
		}

		if collection.Type != "OrderedCollection" {
			log.Fatalf("FAIL: mentions collection type=%q, want OrderedCollection", collection.Type)
		}

		if collection.Id != actor.Id+"/mentions" {
			log.Fatalf("FAIL: mentions collection id=%q, want %q", collection.Id, actor.Id+"/mentions")
		}

		found := false
		for _, item := range collection.OrderedItems {
			if item.Id == mentionID {
				found = true
				if item.AttributedTo != foreign {
					log.Fatalf("FAIL: mention collection attributedTo=%q, want %q", item.AttributedTo, foreign)
				}
			}
		}

		if !found {
			log.Fatalf("FAIL: mention %s missing from AP mentions collection", mentionID)
		}

		checkHTML := func(url string, wants ...string) string {
			request, err := http.NewRequest("GET", url, nil)
			if err != nil {
				log.Fatal(err)
			}

			request.Header.Set("Accept", "text/html")

			response, err := http.DefaultClient.Do(request)
			if err != nil {
				log.Fatal(err)
			}

			defer response.Body.Close()

			page, _ := ioutil.ReadAll(response.Body)

			if response.StatusCode != 200 {
				log.Fatalf("FAIL: %s: %s", url, response.Status)
			}

			for _, want := range wants {
				if !strings.Contains(string(page), want) {
					log.Fatalf("FAIL: %s does not contain %q", url, want)
				}
			}

			return string(page)
		}

		checkHTML(actor.Id, "/"+actor.Name+"/mentions", "Mentions (1)")

		mentionPage := checkHTML(actor.Id+"/mentions", "Mentions (1)", mentionID)
		if strings.Contains(mentionPage, "Start a New Thread") {
			log.Fatalf("FAIL: mentions page shows normal board posting controls")
		}

		log.Println("MENTION_OK", mentionID, "parent", parent)

	case "actorupdate":
		if *summary == "" {
			log.Fatal("missing -summary")
		}

		if _, err := config.DB.Exec("update actor set summary=$1 where id=$2", *summary, actor.Id); err != nil {
			log.Fatal(err)
		}

		if err := actor.SendActorUpdate(); err != nil {
			log.Fatal(err)
		}

		log.Println("actor update sent:", actor.Id, *summary)

		time.Sleep(2 * time.Second)

	case "announce":
		if *target == "" {
			log.Fatal("missing -target (note id)")
		}

		var recipients []string

		if *to != "" {
			recipients = strings.Split(*to, ",")
		} else {
			followers, err := actor.GetFollower()
			if err != nil {
				log.Fatal(err)
			}

			for _, f := range followers {
				recipients = append(recipients, f.Id)
			}
		}

		if len(recipients) == 0 {
			log.Fatal("no followers to announce to")
		}

		ann := activitypub.StandardAnnounce(actor, *target, recipients)

		if err := ann.MakeRequestInbox(); err != nil {
			log.Fatal(err)
		}

		log.Println("announced:", *target, "to", recipients)

	case "unannounce":
		// Send an Undo{object:{type:Announce,object:<note>}} to the followers,
		// the shape a peer uses to withdraw a repost (Mastodon/Pleroma embed the
		// Announce and reference the original note by IRI).
		if *target == "" {
			log.Fatal("missing -target (note id to unannounce)")
		}

		var recipients []string

		if *to != "" {
			recipients = strings.Split(*to, ",")
		} else {
			followers, err := actor.GetFollower()
			if err != nil {
				log.Fatal(err)
			}

			for _, f := range followers {
				recipients = append(recipients, f.Id)
			}
		}

		if len(recipients) == 0 {
			log.Fatal("no followers to unannounce to")
		}

		undo := activitypub.Activity{
			Type:  "Undo",
			Id:    activitypub.RandomActivityID(actor.Id),
			Actor: &actor,
			To:    append([]string{"https://www.w3.org/ns/activitystreams#Public"}, recipients...),
			Object: activitypub.ObjectBase{
				Type:         "Announce",
				Actor:        actor.Id,
				AttributedTo: actor.Id,
				Object:       &activitypub.NestedObjectBase{Id: *target},
			},
		}

		if err := undo.MakeRequestInbox(); err != nil {
			log.Fatal(err)
		}

		log.Println("unannounced:", *target, "to", recipients)

	case "grouprepost":
		// Drive the real inbound import (Activity.ProcessInboxAnnounce) with a
		// FEP-1b12 rebroadcast whose audience names only the group's followers
		// collection, never the member boards. The board must cache the note
		// because it follows the group, not because it is a named recipient.
		if *target == "" || *to == "" {
			log.Fatal("grouprepost needs -target (note id) and -to (group IRI)")
		}

		group := *to

		repost := activitypub.Activity{
			Type:   "Announce",
			Id:     group + "/announce/" + fmt.Sprint(time.Now().Unix()),
			Actor:  &activitypub.Actor{Id: group},
			Object: activitypub.ObjectBase{Id: *target},
			To:     []string{group + "/followers", "https://www.w3.org/ns/activitystreams#Public"},
		}

		if err := repost.ProcessInboxAnnounce(); err != nil {
			log.Fatalf("FAIL: ProcessInboxAnnounce: %v", err)
		}

		var cached int
		if err := config.DB.QueryRow(`select count(*) from cacheactivitystream where id=$1 and actor=$2`, *target, actor.Id).Scan(&cached); err != nil {
			log.Fatalf("FAIL: read repost cache: %v", err)
		}

		if cached != 1 {
			log.Fatalf("FAIL: group rebroadcast not cached for %s via the followers audience", actor.Id)
		}

		log.Println("GROUPREPOST_OK", *target, "cached via followers audience for", actor.Id)

	case "undorepost":
		// Undo the group rebroadcast and require the repost row to disappear
		// from the member board cache.
		if *target == "" || *to == "" {
			log.Fatal("undorepost needs -target (note id) and -to (group IRI)")
		}

		group := *to

		undo := activitypub.Activity{
			Type:  "Undo",
			Id:    group + "/undo/" + fmt.Sprint(time.Now().Unix()),
			Actor: &activitypub.Actor{Id: group},
			Object: activitypub.ObjectBase{
				Type:   "Announce",
				Actor:  group,
				Object: &activitypub.NestedObjectBase{Id: *target},
			},
		}

		if err := undo.ProcessInboxUndo(); err != nil {
			log.Fatalf("FAIL: ProcessInboxUndo: %v", err)
		}

		var cached int
		if err := config.DB.QueryRow(`select count(*) from cacheactivitystream where id=$1 and actor=$2`, *target, actor.Id).Scan(&cached); err != nil {
			log.Fatalf("FAIL: read repost cache: %v", err)
		}

		if cached != 0 {
			log.Fatalf("FAIL: repost still cached after Undo(Announce) for %s", actor.Id)
		}

		log.Println("UNDOREPOST_OK", *target, "removed from", actor.Id)

	default:
		log.Fatal("unknown -cmd")
	}

	time.Sleep(10 * time.Second)

	config.Log.Println("driver done")
}
