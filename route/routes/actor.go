package routes

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/ioutil"
	"mime/multipart"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/FChannel0/FChannel-Server/activitypub"
	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/db"
	"github.com/FChannel0/FChannel-Server/post"
	"github.com/FChannel0/FChannel-Server/route"
	"github.com/FChannel0/FChannel-Server/util"
	"github.com/FChannel0/FChannel-Server/webfinger"
	"github.com/gofiber/fiber/v2"
)

// resolveLocalRecipient maps an audience address to a local actor. Public
// addresses, collection IRIs and unknown actors are not deliverable and
// report not-ok instead of failing the whole inbox request.
func resolveLocalRecipient(address string) (activitypub.Actor, bool) {
	if activitypub.IsNonActorAddress(address) {
		return activitypub.Actor{}, false
	}

	actor, err := activitypub.GetActorFromDB(address)
	if err != nil || actor.Id == "" {
		return activitypub.Actor{}, false
	}

	return actor, true
}

func ActorInbox(ctx *fiber.Ctx) error {
	actor, err := activitypub.GetActorFromDB(config.Domain + "/" + ctx.Params("actor"))
	if err != nil || actor.Id == "" || actor.Name == "overboard" {
		return ctx.SendStatus(404)
	}

	return ActorInboxActivity(ctx)
}

// ActorInboxActivity contains the shared inbox processing used for both board
// inboxes and the shared/instance inbox.
func ActorInboxActivity(ctx *fiber.Ctx) error {
	if config.ApDebug {
		body := ctx.Body()
		if len(body) > 400 {
			body = body[:400]
		}
		config.Log.Printf("APDEBUG inbox %s: %s", ctx.Path(), body)
	}

	activity, err := activitypub.GetActivityFromJson(ctx)

	if err != nil {
		return route.Send400(ctx, "invalid ActivityPub activity")
	}

	trustedActor, ok := activity.Actor.VerifyHeaderSignatureResolved(ctx)
	if !ok {
		if activity.Type == "Accept" || activity.Type == "Reject" {
			// Never answer follow confirmations with a rejection: it can
			// only create a rejection ping-pong loop between two servers.
			if config.ApDebug {
				config.Log.Printf("APDEBUG inbox %s: ignoring unverifiable %s from %s", ctx.Path(), activity.Type, activity.Actor.Id)
			}
			return ctx.Status(fiber.StatusAccepted).SendString("")
		}

		if config.ApDebug {
			config.Log.Printf("APDEBUG inbox %s: rejecting incoming %s from %s", ctx.Path(), activity.Type, activity.Actor.Id)
		}
		// The request was received; the Reject answer is best-effort and runs
		// off the request path. Acknowledge asynchronously rather than
		// surfacing the delivery result, so the sender does not requeue a
		// request we already accepted.
		rejectPath := ctx.Path()
		response := activity.Reject()
		go func() {
			if err := response.MakeRequestInbox(); err != nil {
				config.Log.Printf("APDEBUG inbox %s: reject delivery failed: %v", rejectPath, err)
			}
		}()

		return ctx.Status(fiber.StatusAccepted).SendString("")
	}

	activity.Actor = &trustedActor

	// An incoming document in the standard dialect marks the sender's
	// instance as a standard peer so the answer (Accept, Announce, ...) is
	// serialized the same way even when a nodeinfo probe is impossible, as
	// with hidden services behind a slow proxy.
	if activitypub.LooksStandardActivity(ctx.Body()) {
		activitypub.MarkPeerStandard(activity.Actor.Id)
	}

	switch activity.Type {
	case "Create":
		// Standard servers address Create with #Public and collection
		// IRIs; only addresses resolving to a local actor are processed.
		// Relaying to the receiving board's own followers is preserved
		// only for interactions the board is actually participating in.
		offBoard := activitypub.IsOffBoardInteraction(activity.Object)

		for _, e := range activity.To {
			target, ok := resolveLocalRecipient(e)
			if !ok {
				continue
			}

			if err := target.ProcessInboxCreate(activity); err != nil {
				config.Log.Printf("Create processing for %s: %v", e, err)
				continue
			}

			if offBoard {
				if config.ApDebug {
					config.Log.Printf("APDEBUG skip relay for off-board interaction %s to %s", activity.Object.Id, e)
				}
				continue
			}

			if err := target.SendToFollowers(activity); err != nil {
				config.Log.Printf("Create relay for %s: %v", e, err)
			}
		}

		for _, e := range activity.Cc {
			target, ok := resolveLocalRecipient(e)
			if !ok {
				continue
			}

			if err := target.ProcessInboxCreate(activity); err != nil {
				config.Log.Printf("Create processing for %s: %v", e, err)
			}
		}

		break
	case "Announce":
		if err := activity.ProcessInboxAnnounce(); err != nil {
			config.Log.Printf("Announce processing: %v", err)
		}

		break
	case "Update":
		if updated, ok := activity.ActorUpdateFromJson(ctx.Body()); ok {
			if err := activity.ProcessInboxActorUpdate(updated); err != nil {
				config.Log.Printf("actor Update processing: %v", err)
			}
		} else if err := activity.ProcessInboxUpdate(); err != nil {
			config.Log.Printf("Update processing: %v", err)
		}

		break
	case "Delete":
		for _, e := range append(append([]string{}, activity.To...), activity.Cc...) {
			actor, ok := resolveLocalRecipient(e)
			if !ok {
				continue
			}

			if actor.Id != config.Domain {
				if activity.Object.Replies.OrderedItems != nil {
					for _, k := range activity.Object.Replies.OrderedItems {
						if err := k.Tombstone(); err != nil {
							return util.MakeError(err, "ActorInbox")
						}
					}
				}

				if err := activity.Object.Tombstone(); err != nil {
					return util.MakeError(err, "ActorInbox")
				}

				if err := actor.UnArchiveLast(); err != nil {
					return util.MakeError(err, "ActorInbox")
				}
				break
			}
		}
		break

	case "Follow":
		// Standard followers (Mastodon, Mitra) name the followed actor in
		// "object"; the legacy FChannel dialect also repeats it in "to".
		// Resolve the local recipient from either so a Follow that only
		// carries the target in "object" is accepted instead of erroring.
		recipients := make([]string, 0, len(activity.To)+1)

		if activity.Object.Actor != "" {
			recipients = append(recipients, activity.Object.Actor)
		}

		recipients = append(recipients, activity.To...)

		matched := false

		for _, e := range recipients {
			if _, err := activitypub.GetActorFromDB(e); err != nil {
				continue
			}

			matched = true

			response := activity.AcceptFollow()
			response, err := response.SetActorFollower()

			if err != nil {
				return util.MakeError(err, "ActorInbox")
			}

			if err := response.MakeRequestInbox(); err != nil {
				return util.MakeError(err, "ActorInbox")
			}

			response.AutoSubscribeBack()

			break
		}

		if !matched && config.ApDebug {
			config.Log.Printf("APDEBUG follow for unknown recipient: object=%s to=%v", activity.Object.Actor, activity.To)
		}

		break

	case "Accept":
		if activitypub.UseStandardFormat(activity.Actor.Id) {
			if err := activity.HandleFollowConfirmation(true); err != nil {
				return util.MakeError(err, "ActorInbox")
			}
		} else if activity.Object.Object != nil && activity.Object.Object.Type == "Follow" {
			if _, err := activity.SetActorFollowing(); err != nil {
				return util.MakeError(err, "ActorInbox")
			}
		} else if err := activity.HandleFollowConfirmation(true); err != nil {
			return util.MakeError(err, "ActorInbox")
		}

		break
	case "Reject":
		if activitypub.UseStandardFormat(activity.Actor.Id) {
			if err := activity.HandleFollowConfirmation(false); err != nil {
				return util.MakeError(err, "ActorInbox")
			}
		} else if activity.Object.Object != nil && activity.Object.Object.Type == "Follow" {
			config.Log.Println("follow rejected")
			if _, err := activity.SetActorFollowing(); err != nil {
				return util.MakeError(err, "ActorInbox")
			}
		} else if err := activity.HandleFollowConfirmation(false); err != nil {
			return util.MakeError(err, "ActorInbox")
		}

		break
	case "Undo":
		if err := activity.ProcessInboxUndo(); err != nil {
			config.Log.Printf("Undo processing: %v", err)
		}

		break
	}

	// An inbox acknowledges a well-formed, signature-verified activity with
	// 202 Accepted: the outcome of applying it is not reported back through
	// the HTTP response, so a delivering peer (Mastodon, Mitra) treats the
	// POST as accepted and does not requeue it. Returning 200 (implying
	// synchronous completion) or a 5xx on a self-inflicted processing error
	// only provokes duplicate deliveries.
	return ctx.Status(fiber.StatusAccepted).SendString("")
}

func PostActorOutbox(ctx *fiber.Ctx) error {
	//var activity activitypub.Activity
	actor, err := webfinger.GetActorFromPath(ctx.Path(), "/")
	if err != nil {
		return util.MakeError(err, "ActorOutbox")
	}

	if activitypub.AcceptActivity(ctx.Get("Accept")) {
		actor.GetOutbox(ctx)
		return nil
	}

	return route.ParseOutboxRequest(ctx, actor)
}

func ActorFollowing(ctx *fiber.Ctx) error {
	actor, _ := activitypub.GetActorFromDB(config.Domain + "/" + ctx.Params("actor"))
	return actor.GetFollowingResp(ctx)
}

func ActorFollowers(ctx *fiber.Ctx) error {
	actor, _ := activitypub.GetActorFromDB(config.Domain + "/" + ctx.Params("actor"))
	return actor.GetFollowersResp(ctx)
}

func ActorMembers(ctx *fiber.Ctx) error {
	actor, _ := activitypub.GetActorFromDB(config.Domain + "/" + ctx.Params("actor"))

	if actor.Id == "" {
		return ctx.SendStatus(404)
	}

	return actor.GetMembersResp(ctx)
}

func MakeActorPost(ctx *fiber.Ctx) error {
	var ban db.Ban
	ban.IP, ban.Reason, ban.Date, ban.Expires, _ = db.IsIPBanned(ctx.IP())
	if len(ban.IP) > 1 {
		return ctx.Redirect(ctx.BaseURL()+"/banned", 301)
	}

	header, _ := ctx.FormFile("file")

	if ctx.FormValue("inReplyTo") == "" && header == nil {
		return route.Send400(ctx, "Media is required for new threads.")
	}

	if ctx.FormValue("inReplyTo") != "" && ctx.FormValue("inReplyTo") != "NaN" && !db.IsValidThread(ctx.FormValue("inReplyTo")) {
		return route.Send400(ctx, "\""+ctx.FormValue("inReplyTo")+"\" is not a valid thread on this server")
	}

	var file multipart.File

	if header != nil {
		file, _ = header.Open()
	}

	if file != nil && len(header.Filename) > 256 {
		return route.Send400(ctx, "Filename too long, maximum length is 256 characters")
	}

	if file != nil && header.Size > (int64(config.MaxAttachmentSize)<<20) {
		return route.Send400(ctx, "File too large, maximum file size is "+util.ConvertSize(int64(config.MaxAttachmentSize)))
	}

	if is, _, regex := util.IsPostBlacklist(ctx.FormValue("comment")); is {
		config.Log.Println("Blacklist post blocked \nRegex: " + regex + "\n" + ctx.FormValue("comment"))
		return ctx.Redirect(ctx.BaseURL()+"/", 301)
	}

	if ctx.FormValue("inReplyTo") == "" || file == nil {
		if strings.TrimSpace(ctx.FormValue("comment")) == "" && ctx.FormValue("subject") == "" {
			return route.Send400(ctx, "Subject or Comment is required")
		}
	}

	if len(ctx.FormValue("comment")) > 4500 {
		return route.Send400(ctx, "Comment is longer than 4500 characters")
	}

	if strings.Count(ctx.FormValue("comment"), "\r\n") > 50 || strings.Count(ctx.FormValue("comment"), "\n") > 50 || strings.Count(ctx.FormValue("comment"), "\r") > 50 {
		return route.Send400(ctx, "Too many newlines in comment")
	}

	if len(ctx.FormValue("subject")) > 100 || len(ctx.FormValue("name")) > 100 || len(ctx.FormValue("options")) > 100 {
		return route.Send400(ctx, "Name, Subject, or Options field(s) contain more than 100 characters")
	}

	if ctx.FormValue("captcha") == "" {
		return route.Send403(ctx, "No captcha provided")
	}

	b := bytes.Buffer{}
	we := multipart.NewWriter(&b)

	if file != nil {
		var fw io.Writer

		fw, err := we.CreateFormFile("file", header.Filename)

		if err != nil {
			return util.MakeError(err, "ActorPost")
		}
		_, err = io.Copy(fw, file)

		if err != nil {
			return util.MakeError(err, "ActorPost")
		}
	}

	reply, _ := post.ParseCommentForReply(ctx.FormValue("comment"))

	form, _ := ctx.MultipartForm()

	if form.Value == nil {
		return util.MakeError(errors.New("form value nil"), "ActorPost")
	}

	for key, r0 := range form.Value {
		if key == "captcha" {
			err := we.WriteField(key, ctx.FormValue("captchaCode")+":"+ctx.FormValue("captcha"))
			if err != nil {
				return util.MakeError(err, "ActorPost")
			}
		} else if key == "name" {
			name, tripcode, _ := post.CreateNameTripCode(ctx)

			err := we.WriteField(key, name)
			if err != nil {
				return util.MakeError(err, "ActorPost")
			}

			err = we.WriteField("tripcode", tripcode)
			if err != nil {
				return util.MakeError(err, "ActorPost")
			}
		} else {
			err := we.WriteField(key, r0[0])
			if err != nil {
				return util.MakeError(err, "ActorPost")
			}
		}
	}

	if (ctx.FormValue("inReplyTo") == "" || ctx.FormValue("inReplyTo") == "NaN") && reply != "" {
		err := we.WriteField("inReplyTo", reply)
		if err != nil {
			return util.MakeError(err, "ActorPost")
		}
	}

	we.Close()

	sendTo := ctx.FormValue("sendTo")

	re := regexp.MustCompile(`.+\/`)
	actorid := strings.TrimSuffix(re.FindString(ctx.FormValue("inReplyTo")), "/")
	actor, err := activitypub.GetActor(actorid)
	if err == nil {
		local, _ := actor.IsLocal()
		if local {
			sendTo = actor.Outbox
		}
	} else {
		query := `select id from following where following = $1 AND following != $2 LIMIT 1;`
		if err := config.DB.QueryRow(query, actorid, config.Domain+"/overboard").Scan(&actorid); err == nil {
			if actor, err := activitypub.GetActor(actorid); err == nil {
				sendTo = actor.Outbox
			}
		}
	}
	//actorid := strings.TrimSuffix(re.FindString(ctx.FormValue("inReplyTo")), "/")
	//sendTo = actorid + "/outbox"
	//actor, _ := webfinger.GetActorFromPath(actorid, "/")
	//sendTo = actor.Outbox
	//}
	//}

	req, err := http.NewRequest("POST", sendTo, &b)

	if err != nil {
		return util.MakeError(err, "ActorPost")
	}

	req.Header.Set("Content-Type", we.FormDataContentType())
	req.Header.Set("PosterIP", ctx.IP())

	resp, err := util.RouteProxy(req)

	if err != nil {
		return util.MakeError(err, "ActorPost")
	}

	defer resp.Body.Close()
	body, _ := ioutil.ReadAll(resp.Body)

	if resp.StatusCode == 200 {
		var postid string
		var obj activitypub.ObjectBase

		obj = post.ParseOptions(ctx, obj)
		re := regexp.MustCompile(`\S*\|`)
		postid = re.ReplaceAllString(string(body), "${1}")
		if len(postid) > 0 {
			ctx.Set("postid", postid)
		}
		for _, e := range obj.Option {
			if e == "noko" || e == "nokosage" {
				return ctx.Redirect(ctx.BaseURL()+"/"+ctx.FormValue("boardName")+"/"+util.ShortURL(ctx.FormValue("sendTo"), string(body)), 301)
			}
		}

		if ctx.FormValue("returnTo") == "catalog" {
			return ctx.Redirect(ctx.BaseURL()+"/"+ctx.FormValue("boardName")+"/catalog", 301)
		} else {
			return ctx.Redirect(ctx.BaseURL()+"/"+ctx.FormValue("boardName"), 301)
		}
	}

	if resp.StatusCode == 403 {
		return ctx.Render("403", fiber.Map{
			"message": string(body),
		})
	}

	// The outbox refused the post, so nothing was written or delivered.
	// Redirecting to the board as if it had worked made the submission vanish
	// without a trace for the poster.
	config.Log.Printf("ActorPost %s answered %s: %s", sendTo, resp.Status, strings.TrimSpace(string(body)))

	return route.Send500(ctx, errors.New(strings.TrimSpace(string(body))),
		"Your post was not published. It was not delivered to the fediverse either, so please try again.")
}

func ActorPost(ctx *fiber.Ctx) error {
	actor, err := activitypub.GetActorByNameFromDB(ctx.Params("actor"))

	if err != nil || actor.Id == "" {
		return ctx.Status(404).Render("404", fiber.Map{})
	}

	// this is a activitpub json request return json instead of html page
	if activitypub.AcceptActivity(ctx.Get("Accept")) {
		return route.GetActorPost(ctx, ctx.Path())
	}

	re := regexp.MustCompile("\\w+$")
	postId := re.FindString(ctx.Path())

	inReplyTo, _ := db.GetPostIDFromNum(postId)

	// check if actually OP if not redirect to op to get full thread
	var obj = activitypub.ObjectBase{Id: inReplyTo}
	if OP, _ := obj.GetOP(); OP != obj.Id {
		return ctx.Redirect(ctx.BaseURL()+"/"+actor.Name+"/"+util.ShortURL(actor.Outbox, OP)+"#"+util.ShortURL(actor.Outbox, inReplyTo), http.StatusMovedPermanently)
	}

	collection, err := obj.GetCollectionFromPath()

	if err != nil {
		return ctx.Status(404).Render("404", fiber.Map{})
	}

	var data route.PageData

	if collection.Actor.Id != "" {
		data.Board.Post.Actor = collection.Actor.Id
		data.Board.InReplyTo = inReplyTo
	}

	if len(collection.OrderedItems) > 0 {
		data.Posts = append(data.Posts, collection.OrderedItems[0])
	}

	data.Board.Name = actor.Name
	data.Board.PrefName = actor.PreferredUsername
	data.Board.To = actor.Outbox
	data.Board.Actor = actor
	data.Board.Summary = actor.Summary
	data.Board.ModCred, _ = util.GetPasswordFromSession(ctx)
	data.Board.Domain = config.Domain
	data.Board.Restricted = actor.Restricted
	data.ReturnTo = "feed"
	data.PostType = "reply"

	if len(data.Posts) > 0 {
		data.PostId = util.ShortURL(data.Board.To, data.Posts[0].Id)
	}

	capt, err := util.GetRandomCaptcha()
	if err != nil {
		return util.MakeError(err, "PostGet")
	}
	data.Board.Captcha = config.Domain + "/" + capt
	data.Board.CaptchaCode = post.GetCaptchaCode(data.Board.Captcha)

	data.Instance, err = activitypub.GetActorFromDB(config.Domain)
	if err != nil {
		return util.MakeError(err, "PostGet")
	}

	data.Key = config.Key
	data.Boards = webfinger.Boards

	data.Title = "/" + data.Board.Name + "/ - " + data.PostId

	if len(data.Posts) > 0 {
		data.Meta.Description = data.Posts[0].Content
		data.Meta.Url = data.Posts[0].Id
		data.Meta.Title = data.Posts[0].Name
		data.Meta.Preview = data.Posts[0].Preview.Href
	}

	data.Themes = &config.Themes
	data.ThemeCookie = route.GetThemeCookie(ctx)

	return ctx.Render("npost", fiber.Map{
		"page": data,
	}, "layouts/main")
}

func ActorCatalog(ctx *fiber.Ctx) error {
	actorName := ctx.Params("actor")
	actor, err := activitypub.GetActorByNameFromDB(actorName)

	if err != nil {
		return util.MakeError(err, "ActorCatalog")
	}

	collection, err := actor.GetCatalogCollection()

	if err != nil {
		return util.MakeError(err, "ActorCatalog")
	}

	var data route.PageData
	data.Board.Name = actor.Name
	data.Board.PrefName = actor.PreferredUsername
	data.Board.InReplyTo = ""
	data.Board.To = actor.Outbox
	data.Board.Actor = actor
	data.Board.Summary = actor.Summary
	data.Board.ModCred, _ = util.GetPasswordFromSession(ctx)
	data.Board.Domain = config.Domain
	data.Board.Restricted = actor.Restricted
	data.Key = config.Key
	data.ReturnTo = "catalog"
	data.PostType = "new"

	data.Board.Post.Actor = actor.Id

	data.Instance, err = activitypub.GetActorFromDB(config.Domain)
	if err != nil {
		return util.MakeError(err, "CatalogGet")
	}

	capt, err := util.GetRandomCaptcha()
	if err != nil {
		return util.MakeError(err, "CatalogGet")
	}

	data.Board.Captcha = config.Domain + "/" + capt
	data.Board.CaptchaCode = post.GetCaptchaCode(data.Board.Captcha)

	data.Title = "/" + data.Board.Name + "/ - catalog"

	data.Boards = webfinger.Boards
	data.Posts = collection.OrderedItems

	data.Meta.Description = data.Board.Summary
	data.Meta.Url = data.Board.Actor.Id
	data.Meta.Title = data.Title

	data.Themes = &config.Themes
	data.ThemeCookie = route.GetThemeCookie(ctx)

	return ctx.Render("catalog", fiber.Map{
		"page": data,
	}, "layouts/main")
}

func ActorFlash(ctx *fiber.Ctx) error {
	actor, err := activitypub.GetActorByNameFromDB("f")

	if err != nil {
		return ctx.Status(404).Render("404", fiber.Map{})
	}

	if activitypub.AcceptActivity(ctx.Get("Accept")) {
		actor.GetInfoResp(ctx)
		return nil
	}

	var page int
	if postNum := ctx.Query("page"); postNum != "" {
		if page, err = strconv.Atoi(postNum); err != nil {
			return util.MakeError(err, "OutboxGet")
		}
	}

	collection, err := actor.WantToServePage(page)
	if err != nil {
		return util.MakeError(err, "OutboxGet")
	}

	var offset = 15
	var pages []int
	pageLimit := (float64(collection.TotalItems) / float64(offset))

	if pageLimit > 11 {
		pageLimit = 11
	}

	for i := 0.0; i < pageLimit; i++ {
		pages = append(pages, int(i))
	}

	var data route.PageData
	data.Board.Name = actor.Name
	data.Board.PrefName = actor.PreferredUsername
	data.Board.Summary = actor.Summary
	data.Board.InReplyTo = ""
	data.Board.To = actor.Outbox
	data.Board.Actor = actor
	data.Board.ModCred, _ = util.GetPasswordFromSession(ctx)
	data.Board.Domain = config.Domain
	data.Board.Restricted = actor.Restricted
	data.CurrentPage = page
	data.ReturnTo = "feed"
	data.PostType = "new"

	data.Board.Post.Actor = actor.Id

	capt, err := util.GetRandomCaptcha()
	if err != nil {
		return util.MakeError(err, "OutboxGet")
	}
	data.Board.Captcha = config.Domain + "/" + capt
	data.Board.CaptchaCode = post.GetCaptchaCode(data.Board.Captcha)

	data.Title = "/" + actor.Name + "/ - " + actor.PreferredUsername

	data.Key = config.Key

	data.Boards = webfinger.Boards
	data.Posts = collection.OrderedItems

	data.Pages = pages
	data.TotalPage = len(data.Pages) - 1

	data.Meta.Description = data.Board.Summary
	data.Meta.Url = data.Board.Actor.Id
	data.Meta.Title = data.Title

	data.Themes = &config.Themes
	data.ThemeCookie = route.GetThemeCookie(ctx)

	return ctx.Render("flash", fiber.Map{
		"page": data,
	}, "layouts/main")
}

func ActorPosts(ctx *fiber.Ctx) error {
	actor, err := activitypub.GetActorByNameFromDB(ctx.Params("actor"))

	if err != nil {
		return ctx.Status(404).Render("404", fiber.Map{})
	}

	if activitypub.AcceptActivity(ctx.Get("Accept")) {
		actor.GetInfoResp(ctx)
		return nil
	}

	var page int
	if postNum := ctx.Query("page"); postNum != "" {
		if page, err = strconv.Atoi(postNum); err != nil {
			return util.MakeError(err, "OutboxGet")
		}
	}

	collection, err := actor.WantToServePage(page)
	if err != nil {
		return util.MakeError(err, "OutboxGet")
	}

	var offset = 15
	var pages []int
	pageLimit := (float64(collection.TotalItems) / float64(offset))

	if pageLimit > 11 && actor.Name != "overboard" {
		pageLimit = 11
	}

	for i := 0.0; i < pageLimit; i++ {
		pages = append(pages, int(i))
	}

	var data route.PageData
	data.Board.Name = actor.Name
	data.Board.PrefName = actor.PreferredUsername
	data.Board.Summary = actor.Summary
	data.Board.InReplyTo = ""
	data.Board.To = actor.Outbox
	data.Board.Actor = actor
	data.Board.ModCred, _ = util.GetPasswordFromSession(ctx)
	data.Board.Domain = config.Domain
	data.Board.Restricted = actor.Restricted
	data.CurrentPage = page
	data.ReturnTo = "feed"
	data.PostType = "new"

	data.Board.Post.Actor = actor.Id

	capt, err := util.GetRandomCaptcha()
	if err != nil {
		return util.MakeError(err, "OutboxGet")
	}
	data.Board.Captcha = config.Domain + "/" + capt
	data.Board.CaptchaCode = post.GetCaptchaCode(data.Board.Captcha)

	data.Title = "/" + actor.Name + "/ - " + actor.PreferredUsername

	data.Key = config.Key

	data.Boards = webfinger.Boards
	data.Posts = collection.OrderedItems

	data.Pages = pages
	data.TotalPage = len(data.Pages) - 1

	data.Meta.Description = data.Board.Summary
	data.Meta.Url = data.Board.Actor.Id
	data.Meta.Title = data.Title

	data.Themes = &config.Themes
	data.ThemeCookie = route.GetThemeCookie(ctx)

	return ctx.Render("nposts", fiber.Map{
		"page": data,
	}, "layouts/main")
}

func ActorMentions(ctx *fiber.Ctx) error {
	actor, err := activitypub.GetActorByNameFromDB(ctx.Params("actor"))

	if err != nil {
		return ctx.Status(404).Render("404", fiber.Map{})
	}

	var page int
	if postNum := ctx.Query("page"); postNum != "" {
		if page, err = strconv.Atoi(postNum); err != nil {
			return util.MakeError(err, "ActorMentions")
		}
	}

	collection, err := actor.GetMentionsCollection(page)

	if err != nil {
		return util.MakeError(err, "ActorMentions")
	}

	if activitypub.AcceptActivity(ctx.Get("Accept")) {
		enc, err := json.Marshal(collection)
		if err != nil {
			return util.MakeError(err, "ActorMentions")
		}

		ctx.Response().Header.Set("Content-Type", config.ActivityStreams)
		_, err = ctx.Write(enc)

		return util.MakeError(err, "ActorMentions")
	}

	var offset = 15
	var pages []int
	pageLimit := (float64(collection.TotalItems) / float64(offset))

	if pageLimit > 11 && actor.Name != "overboard" {
		pageLimit = 11
	}

	for i := 0.0; i < pageLimit; i++ {
		pages = append(pages, int(i))
	}

	var data route.PageData
	data.Board.Name = actor.Name
	data.Board.PrefName = actor.PreferredUsername
	data.Board.Summary = actor.Summary
	data.Board.InReplyTo = ""
	data.Board.To = actor.Outbox
	data.Board.Actor = actor
	data.Board.ModCred, _ = util.GetPasswordFromSession(ctx)
	data.Board.Domain = config.Domain
	data.Board.Restricted = actor.Restricted
	data.CurrentPage = page
	data.ReturnTo = "mentions"
	data.PostType = "mentions"

	data.Board.Post.Actor = actor.Id

	capt, err := util.GetRandomCaptcha()
	if err != nil {
		return util.MakeError(err, "ActorMentions")
	}
	data.Board.Captcha = config.Domain + "/" + capt
	data.Board.CaptchaCode = post.GetCaptchaCode(data.Board.Captcha)

	data.Title = "/" + actor.Name + "/ - mentions"

	data.Key = config.Key

	data.Boards = webfinger.Boards
	data.Posts = collection.OrderedItems

	data.Pages = pages
	data.TotalPage = len(data.Pages) - 1

	data.Meta.Description = data.Board.Summary
	data.Meta.Url = actor.Id + "/mentions"
	data.Meta.Title = data.Title

	data.Themes = &config.Themes
	data.ThemeCookie = route.GetThemeCookie(ctx)

	return ctx.Render("mentions", fiber.Map{
		"page": data,
	}, "layouts/main")
}

func ActorArchive(ctx *fiber.Ctx) error {
	actorName := ctx.Params("actor")
	actor, err := activitypub.GetActorByNameFromDB(actorName)

	if err != nil {
		return util.MakeError(err, "ActorArchive")
	}

	collection, err := actor.GetCollectionType("Archive")

	if err != nil {
		return util.MakeError(err, "ActorArchive")
	}

	var returnData route.PageData
	returnData.Board.Name = actor.Name
	returnData.Board.PrefName = actor.PreferredUsername
	returnData.Board.InReplyTo = ""
	returnData.Board.To = actor.Outbox
	returnData.Board.Actor = actor
	returnData.Board.Summary = actor.Summary
	returnData.Board.ModCred, _ = util.GetPasswordFromSession(ctx)
	returnData.Board.Domain = config.Domain
	returnData.Board.Restricted = actor.Restricted
	returnData.Key = config.Key
	returnData.ReturnTo = "archive"

	returnData.Board.Post.Actor = actor.Id

	returnData.Instance, err = activitypub.GetActorFromDB(config.Domain)

	capt, err := util.GetRandomCaptcha()
	if err != nil {
		return util.MakeError(err, "ActorArchive")
	}
	returnData.Board.Captcha = config.Domain + "/" + capt
	returnData.Board.CaptchaCode = post.GetCaptchaCode(returnData.Board.Captcha)

	returnData.Title = "/" + actor.Name + "/ - " + actor.PreferredUsername

	returnData.Boards = webfinger.Boards

	returnData.Posts = collection.OrderedItems

	returnData.Meta.Description = returnData.Board.Summary
	returnData.Meta.Url = returnData.Board.Actor.Id
	returnData.Meta.Title = returnData.Title

	returnData.Themes = &config.Themes
	returnData.ThemeCookie = route.GetThemeCookie(ctx)

	return ctx.Render("archive", fiber.Map{
		"page": returnData,
	}, "layouts/main")
}

func GetActorOutbox(ctx *fiber.Ctx) error {
	actor, err := webfinger.GetActorFromPath(ctx.Path(), "/")
	if err != nil || actor.Id == "" {
		return ctx.SendStatus(404)
	}

	page := strings.EqualFold(ctx.Query("page"), "true")
	doc, err := actor.OutboxDocument(page)
	if err != nil {
		return ctx.SendStatus(404)
	}

	enc, err := json.MarshalIndent(doc, "", "\t")
	if err != nil {
		return util.MakeError(err, "GetActorOutbox")
	}

	ctx.Response().Header.Add("Content-Type", config.ActivityStreams)
	_, err = ctx.Write(enc)

	return err
}
