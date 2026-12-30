package activitypub

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
)

func (activity Activity) AcceptFollow() Activity {
	var accept Activity
	accept.AtContext.Context = activity.AtContext.Context
	accept.Type = "Accept"
	var nActor Actor
	accept.Actor = &nActor
	accept.Actor.Id = activity.Object.Actor
	var nObj ObjectBase
	accept.Object = nObj
	accept.Object.Actor = activity.Actor.Id
	var nNested NestedObjectBase
	accept.Object.Object = &nNested
	accept.Object.Object.Actor = activity.Object.Actor
	accept.Object.Object.Type = "Follow"
	accept.Object.Object.Id = activity.Id
	accept.To = append(accept.To, activity.Actor.Id)
	accept.Id = RandomActivityID(accept.Actor.Id)

	return accept
}

// AutoSubscribeBack implements FChannel's optional mutual-follow feature.
// When a local board has just accepted a Follow (activity is the Accept, so
// Actor is the board and Object.Actor the new follower) and has
// auto-subscribe enabled, it follows the requester back. Every remote lookup
// here is best effort and only logged: a follower on a server that does not
// expose its following collection must not turn into an inbox error.
func (activity Activity) AutoSubscribeBack() {
	alreadyFollowing, err := activity.Actor.IsAlreadyFollowing(activity.Object.Id)
	if err != nil {
		config.Log.Printf("autosubscribe isalreadyfollowing(%s): %v", activity.Object.Id, err)
		return
	}

	objActor, err := FingerActor(activity.Object.Actor)
	if err != nil || objActor.Id == "" {
		return
	}

	reqActivity := Activity{Id: objActor.Following}
	remoteActorFollowingCol, err := reqActivity.GetCollection()
	if err != nil {
		return
	}

	alreadyFollow := false

	for _, e := range remoteActorFollowingCol.Entries() {
		if e.Id == activity.Actor.Id {
			alreadyFollow = true
		}
	}

	autoSub, err := activity.Actor.GetAutoSubscribe()
	if err != nil {
		return
	}

	if autoSub && !alreadyFollow && alreadyFollowing {
		followActivity, err := activity.Actor.MakeFollowActivity(activity.Object.Actor)
		if err != nil {
			return
		}

		if err := followActivity.MakeRequestOutbox(); err != nil {
			config.Log.Printf("autosubscribe outbox: %v", err)
		}
	}
}

func (activity Activity) AddFollowersTo() (Activity, error) {
	activity.To = append(activity.To, activity.Actor.Id)

	for _, e := range activity.To {
		if IsNonActorAddress(e) {
			continue
		}

		reqActivity := Activity{Id: e + "/followers"}
		aFollowers, err := reqActivity.GetCollection()
		if err != nil {
			// Safely fail so we can continue to federate
			config.Log.Printf("failed to get collection from %s: %v", reqActivity.Id, err)
			continue

			// return activity, util.MakeError(err, "AddFollowersTo")
		}

		// get followers of activity actor
		for _, k := range aFollowers.Entries() {
			// Mastodon-style follower pages list Follow activities whose
			// actor property carries the real follower IRI.
			entry := k.Id

			if k.Actor != "" && k.Actor != k.Id {
				entry = k.Actor
			}

			if entry == "" {
				continue
			}

			activity.To = append(activity.To, entry)

			if IsNonActorAddress(entry) {
				continue
			}

			reqActivity := Activity{Id: entry + "/followers"}

			bFollowers, err := reqActivity.GetCollection()
			if err != nil {
				continue
			}

			// get followers of activity actor followers
			for _, j := range bFollowers.Entries() {
				jEntry := j.Id

				if j.Actor != "" && j.Actor != j.Id {
					jEntry = j.Actor
				}

				if jEntry == "" {
					continue
				}

				activity.To = append(activity.To, jEntry)
			}
		}
	}

	var nActivity Activity

	for _, e := range activity.To {
		var alreadyTo = false
		for _, k := range nActivity.To {
			if e == k || e == activity.Actor.Id {
				alreadyTo = true
			}
		}

		if !alreadyTo {
			nActivity.To = append(nActivity.To, e)
		}
	}

	activity.To = nActivity.To

	return activity, nil
}

// collectionTypes are the documents that describe a collection rather than a
// post; an empty one answers an unknown thread IRI and proves nothing.
var collectionTypes = map[string]bool{
	"Collection":            true,
	"OrderedCollection":     true,
	"CollectionPage":        true,
	"OrderedCollectionPage": true,
	"Tombstone":             true,
}

func (activity Activity) CheckValid() (Collection, bool, error) {
	var respCollection Collection

	re := regexp.MustCompile(`(.+\.onion(.+)|.+\.loki(.+)|.+\.i2p(.+))?`)
	if re.MatchString(activity.Id) {
		activity.Id = strings.Replace(activity.Id, "https", "http", 1)
	}

	req, err := http.NewRequest("GET", activity.Id, nil)
	if err != nil {
		return respCollection, false, util.MakeError(err, "CheckValid")
	}

	req.Header.Set("Accept", config.ActivityStreams)

	resp, err := DoSignedAPGetWith(req, activity.Actor)
	if err != nil {
		return respCollection, false, util.MakeError(err, "CheckValid")
	}
	defer resp.Body.Close()

	body, err := readHardenedAPBody(resp)
	if err != nil {
		return respCollection, false, util.MakeError(err, "CheckValid")
	}

	if err := verifyHardenedAPContentType(resp); err != nil {
		return respCollection, false, util.MakeError(err, "CheckValid")
	}

	if err := verifyFetchedAPID(body, resp.Request.URL.String()); err != nil {
		return respCollection, false, nil
	}

	if err := json.Unmarshal(body, &respCollection); err != nil {
		return respCollection, false, util.MakeError(err, "CheckValid")
	}

	if respCollection.AtContext.Context != "https://www.w3.org/ns/activitystreams" {
		return respCollection, false, nil
	}

	// Legacy FChannel dereferences a post IRI into a thread collection whose
	// first item proves the post exists. Standard implementations (Mastodon,
	// Mitra) serve the Note itself at that IRI, without any orderedItems, so
	// the document declaring the requested IRI as its own id is the only
	// existence proof available. Indexing OrderedItems[0] unconditionally
	// here panicked and took the whole instance down whenever somebody quoted
	// or answered a federated note.
	if len(respCollection.OrderedItems) > 0 {
		return respCollection, respCollection.OrderedItems[0].Id != "", nil
	}

	if collectionTypes[respCollection.Type] {
		return respCollection, false, nil
	}

	return respCollection, respCollection.Id != "" && respCollection.Id == activity.Id, nil
}

func (activity Activity) GetCollection() (Collection, error) {
	var nColl Collection

	req, err := http.NewRequest("GET", activity.Id, nil)
	if err != nil {
		return nColl, util.MakeError(err, "GetCollection")
	}

	req.Header.Set("Accept", config.ActivityStreams)
	resp, err := DoSignedAPGetWith(req, activity.Actor)
	if err != nil {
		return nColl, util.MakeError(err, "GetCollection")
	}
	defer resp.Body.Close()

	if resp.StatusCode == 200 {
		body, err := readHardenedAPBody(resp)
		if err != nil {
			return nColl, util.MakeError(err, "GetCollection")
		}

		if err := verifyHardenedAPContentType(resp); err != nil {
			return nColl, util.MakeError(err, "GetCollection")
		}

		if config.ApDebug {
			config.Log.Printf("APDEBUG getcollection %s -> 200, %d bytes", activity.Id, len(body))
		}

		if len(body) > 0 {
			if err := verifyFetchedAPID(body, resp.Request.URL.String()); err != nil {
				return nColl, util.MakeError(err, "GetCollection")
			}

			if err := json.Unmarshal(body, &nColl); err != nil {
				return nColl, util.MakeError(err, "GetCollection")
			}
		}
	} else if config.ApDebug {
		config.Log.Printf("APDEBUG getcollection %s -> %d", activity.Id, resp.StatusCode)
	}

	return nColl, nil
}

func (activity Activity) IsLocal() (bool, error) {

	for _, e := range activity.To {
		if res, _ := GetActorFromDB(e); res.Id != "" {
			return true, nil
		}
	}

	for _, e := range activity.Cc {
		if res, _ := GetActorFromDB(e); res.Id != "" {
			return true, nil
		}
	}

	if activity.Actor != nil {
		if res, _ := GetActorFromDB(activity.Actor.Id); res.Id != "" {
			return true, nil
		}
	}

	return false, nil
}

func (activity Activity) Process() error {
	activityType := activity.Type

	if activityType == "Create" {
		for _, e := range activity.To {
			if res, err := GetActorFromDB(e); res.Id != "" {
				config.Log.Println("actor is in the database")
			} else if err != nil {
				return util.MakeError(err, "Process")
			} else {
				config.Log.Println("actor is NOT in the database")
			}
		}
	} else if activityType == "Follow" {
		// TODO: okay?
		return errors.New("not implemented")
	} else if activityType == "Delete" {
		return errors.New("not implemented")
	}

	return nil
}

func (activity Activity) Reject() Activity {
	var accept Activity
	accept.AtContext.Context = activity.AtContext.Context
	accept.Type = "Reject"
	var nObj ObjectBase
	accept.Object = nObj
	var nActor Actor
	accept.Actor = &nActor
	accept.Actor.Id = activity.Object.Actor
	accept.Object.Actor = activity.Actor.Id
	var nNested NestedObjectBase
	accept.Object.Object = &nNested
	accept.Object.Object.Actor = activity.Object.Actor
	accept.Object.Object.Type = "Follow"
	accept.Object.Object.Id = activity.Id
	accept.To = append(accept.To, activity.Actor.Id)
	accept.Id = RandomActivityID(accept.Actor.Id)

	return accept
}

func (activity Activity) Report(reason string) (bool, error) {
	if isLocal, _ := activity.Object.IsLocal(); !isLocal {
		return false, nil
	}

	reqActivity := Activity{Id: activity.Object.Id}
	activityCol, err := reqActivity.GetCollection()

	if err != nil {
		return false, util.MakeError(err, "Report")
	}

	query := `insert into reported (id, count, board, reason) values ($1, $2, $3, $4)`
	if _, err = config.DB.Exec(query, activity.Object.Object.Id, 1, activityCol.Actor.Id, reason); err != nil {
		return false, util.MakeError(err, "Report")
	}

	return true, nil
}

func (activity Activity) SetActorFollower() (Activity, error) {
	var query string

	alreadyFollower, err := activity.Actor.IsAlreadyFollower(activity.Object.Actor)

	if err != nil {
		return activity, util.MakeError(err, "SetFollower")
	}

	if activity.Actor.Id == activity.Object.Actor {
		activity.Type = "Reject"
		return activity, nil
	}

	if alreadyFollower {
		// Standard peers never cancel a subscription by repeating the
		// Follow (that is an Undo's job); redelivered Follows must be
		// accepted idempotently or the remote queue keeps retrying.
		// The legacy toggle stays for FChannel peers.
		if UseStandardFormat(activity.Object.Actor) {
			activity.Type = "Accept"
			activity.Summary = activity.Object.Actor + " Follow " + activity.Actor.Id

			return activity, nil
		}

		query = `delete from follower where id=$1 and follower=$2`
		if _, err := config.DB.Exec(query, activity.Actor.Id, activity.Object.Actor); err != nil {
			return activity, util.MakeError(err, "SetFollower")
		}

		activity.Type = "Accept"
		activity.Summary = activity.Object.Actor + " Unfollow " + activity.Actor.Id
		return activity, util.MakeError(err, "SetFollower")
	}

	query = `insert into follower (id, follower, activityid) values ($1, $2, $3)`
	if _, err := config.DB.Exec(query, activity.Actor.Id, activity.Object.Actor, activity.Id); err != nil {
		return activity, util.MakeError(err, "SetFollower")
	}

	activity.Type = "Accept"
	activity.Summary = activity.Object.Actor + " Follow " + activity.Actor.Id

	return activity, nil
}

func (activity Activity) SetActorFollowing() (Activity, error) {
	objActor, _ := GetActor(activity.Object.Actor)
	alreadyFollowing, err := objActor.IsAlreadyFollowing(activity.Actor.Id)

	if err != nil {
		return activity, util.MakeError(err, "SetActorFollowing")
	}

	actor, err := FingerActor(activity.Actor.Id)

	if err != nil {
		return activity, util.MakeError(err, "SetActorFollowing")
	}

	reqActivity := Activity{Id: actor.Followers}
	remoteActorFollowerCol, err := reqActivity.GetCollection()

	if err != nil {
		return activity, util.MakeError(err, "SetActorFollowing")
	}

	alreadyFollower := false

	for _, e := range remoteActorFollowerCol.Entries() {
		if e.Id == activity.Object.Actor {
			alreadyFollower = true
		}
	}

	if activity.Actor.Id == activity.Object.Actor {
		activity.Type = "Reject"
		return activity, nil
	}

	var query string

	if alreadyFollowing && alreadyFollower {
		if res, _ := activity.Actor.IsLocal(); !res {
			go activity.Actor.DeleteCache()
		} else if err != nil {
			return activity, util.MakeError(err, "SetActorFollowing")
		}

		query = `delete from following where id=$1 and following=$2`
		if _, err := config.DB.Exec(query, activity.Object.Actor, activity.Actor.Id); err != nil {
			return activity, util.MakeError(err, "SetActorFollowing")
		}

		activity.Type = "Accept"
		activity.Summary = activity.Object.Actor + " Unfollowing " + activity.Actor.Id

		return activity, nil
	}

	if !alreadyFollowing && !alreadyFollower {
		if res, _ := activity.Actor.IsLocal(); !res {
			go activity.Actor.WriteCache()
		}

		query = `insert into following (id, following) values ($1, $2)`
		if _, err := config.DB.Exec(query, activity.Object.Actor, activity.Actor.Id); err != nil {
			return activity, util.MakeError(err, "SetActorFollowing")
		}

		activity.Type = "Accept"
		activity.Summary = activity.Object.Actor + " Following " + activity.Actor.Id

		return activity, nil
	}

	return activity, nil
}

func (activity Activity) MakeRequestInbox() error {
	return activity.makeRequestInbox(activity)
}

// MakeRequestInboxWithLegacy sends a stable AS2 audience to standard peers,
// while legacy FChannel peers keep receiving the historical expanded wire
// format. Delivery recipients are taken from expandedActivity, so followers are
// still reached even when the serialized standard document keeps only the
// audience collections required by AS2/FEP-1b12.
func (activity Activity) MakeRequestInboxWithLegacy(expandedActivity Activity) error {
	if expandedActivity.Type == "" {
		expandedActivity = activity
	}

	return activity.makeRequestInbox(expandedActivity)
}

func (activity Activity) makeRequestInbox(recipientActivity Activity) error {
	if activity.Actor == nil || activity.Actor.Id == "" {
		return util.MakeError(errors.New("missing actor"), "MakeRequestInbox")
	}

	keyActor := activity
	if keyActor.Actor.PublicKey.Id == "" {
		if nActor, err := GetActorFromDB(keyActor.Actor.Id); err == nil && nActor.PublicKey.Id != "" {
			keyActor.Actor = &nActor
		}
	}

	standardPayload := activity
	legacyPayload := recipientActivity
	if legacyPayload.Type == "" {
		legacyPayload = activity
	}

	standardPayload.Actor = keyActor.Actor
	legacyPayload.Actor = keyActor.Actor

	recipients := make([]string, 0, len(recipientActivity.To)+len(recipientActivity.Cc))

	for _, list := range [][]string{recipientActivity.To, recipientActivity.Cc} {
		for _, e := range list {
			if e == keyActor.Actor.Id {
				continue
			}

			// Public addresses and collection IRIs are not deliverable
			// endpoints; followers are expanded by the caller or by
			// AddFollowersTo before this helper is used.
			if IsNonActorAddress(e) {
				continue
			}

			seen := false

			for _, k := range recipients {
				if k == e {
					seen = true
					break
				}
			}

			if !seen {
				recipients = append(recipients, e)
			}
		}
	}

	for _, e := range recipients {
		inbox := ResolveInbox(e)

		if config.ApDebug {
			config.Log.Printf("APDEBUG deliver target=%s inbox=%s", e, inbox)
		}

		name, instance := GetActorAndInstance(inbox)

		if name != "overboard" {
			go func(target string, inbox string, standardPayload Activity, legacyPayload Activity, signer Actor) {
				standard := UseStandardFormat(target)

				payload := standardPayload
				if !standard {
					payload = legacyPayload
				}

				const maxAttempts = 5

				for try := 0; try < maxAttempts; try++ {
					if try > 0 {
						// Linear backoff between retries so a slow or
						// temporarily rejecting peer is not hammered.
						time.Sleep(time.Duration(try) * time.Minute)
					}

					j, err := marshalActivityFor(payload, standard)
					if err != nil {
						config.Log.Printf("deliver %s: cannot serialize activity, giving up: %v", inbox, err)
						return
					}

					req, err := http.NewRequest("POST", inbox, bytes.NewBuffer(j))
					if err != nil {
						config.Log.Printf("deliver %s: cannot build request, giving up: %v", inbox, err)
						return
					}

					date := SignatureDate()
					digest := "SHA-256=" + DigestBody(j)
					path := strings.Replace(inbox, instance, "", 1)
					re := regexp.MustCompile("https?://(www.)?")
					path = re.ReplaceAllString(path, "")
					sig := fmt.Sprintf("(request-target): %s %s\nhost: %s\ndate: %s\ndigest: %s", "post", path, instance, date, digest)
					encSig, err := signer.ActivitySign(sig)

					if err != nil {
						config.Log.Printf("deliver %s: signing failed, giving up: %v", inbox, err)
						return
					}

					if config.ApDebug {
						config.Log.Printf("APDEBUG signing for %s keyId=%q base=%q", inbox, signer.PublicKey.Id, sig)
					}

					signature := fmt.Sprintf("keyId=\"%s\",headers=\"(request-target) host date digest\",signature=\"%s\"", signer.PublicKey.Id, encSig)

					req.Header.Set("User-Agent", "FChannel/"+config.InstanceName)
					req.Header.Set("Content-Type", config.ActivityStreams)
					req.Header.Set("Date", date)
					req.Header.Set("Digest", digest)
					req.Header.Set("Signature", signature)
					req.Host = instance

					resp, err := deliveryClient(req).Do(req)

					if err != nil {
						if config.ApDebug {
							config.Log.Printf("APDEBUG deliver %s attempt %d error: %v", inbox, try, err)
						}
						continue
					}

					status := resp.StatusCode
					resp.Body.Close()

					if config.ApDebug {
						config.Log.Printf("APDEBUG deliver %s attempt %d standard=%v status %d", inbox, try, standard, status)
					}

					if DeliverSucceeded(status) {
						return
					}

					// A non-retryable answer (client error or redirect) is a
					// permanent delivery failure; retrying only burns the peer.
					if !shouldRetryDelivery(status) {
						config.Log.Printf("deliver %s: peer answered %d, not retrying", inbox, status)
						return
					}
				}

				config.Log.Printf("deliver %s: exhausted %d attempts", inbox, maxAttempts)

			}(e, inbox, standardPayload, legacyPayload, *keyActor.Actor)
		}

		time.Sleep(150 * time.Millisecond)
	}

	return nil
}

// deliveryClient builds a client for inbox POST deliveries. It never follows
// redirects: a 3xx would re-POST the activity to a new target while the
// (request-target)/host/digest signature was computed for the original inbox,
// so the redirect either fails verification or silently leaks the signed
// payload to an attacker-chosen host. A 3xx is surfaced as a delivery failure.
func deliveryClient(req *http.Request) *http.Client {
	client := &http.Client{Timeout: 60 * time.Second}

	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	if util.GetPathProxyType(req.URL.Host) == "tor" {
		if torURL, err := url.Parse(config.TorProxy); err == nil {
			client.Transport = &http.Transport{Proxy: http.ProxyURL(torURL)}
		}
	}

	return client
}

// shouldRetryDelivery classifies an inbox response. Only transient conditions
// (server errors, rate limiting, request timeouts) are worth retrying; client
// errors and redirects are permanent and repeated attempts only burn the peer.
func shouldRetryDelivery(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	}

	if status >= 500 {
		return true
	}

	return false
}

func (activity Activity) MakeRequestOutbox() error {
	if activity.Actor != nil && activity.Actor.PublicKey.Id == "" && activity.Actor.Id != "" {
		if nActor, err := GetActorFromDB(activity.Actor.Id); err == nil && nActor.PublicKey.Id != "" {
			activity.Actor = &nActor
		}
	}
	j, _ := json.Marshal(activity)

	if activity.Actor.Outbox == "" {
		return util.MakeError(errors.New("invalid outbox"), "MakeRequestOutbox")
	}

	go func(actor Actor, activity Activity) error {
		var status int
		var try int

		for try != 5 && !DeliverSucceeded(status) {
			time.Sleep(time.Duration(try) * time.Minute)

			req, err := http.NewRequest("POST", activity.Actor.Outbox, bytes.NewBuffer(j))

			if err != nil {
				return util.MakeError(err, "MakeRequestOutbox")
			}

			re := regexp.MustCompile("https?://(www.)?")

			_, instance := GetActorAndInstance(activity.Actor.Id)

			date := SignatureDate()
			digest := "SHA-256=" + DigestBody(j)
			path := strings.Replace(activity.Actor.Outbox, instance, "", 1)
			path = re.ReplaceAllString(path, "")
			sig := fmt.Sprintf("(request-target): %s %s\nhost: %s\ndate: %s\ndigest: %s", "post", path, instance, date, digest)
			encSig, err := activity.Actor.ActivitySign(sig)

			if err != nil {
				return util.MakeError(err, "MakeRequestOutbox")
			}

			if config.ApDebug {
				config.Log.Printf("APDEBUG signing(outbox) for %s keyId=%q base=%q", activity.Actor.Outbox, activity.Actor.PublicKey.Id, sig)
			}

			signature := fmt.Sprintf("keyId=\"%s\",headers=\"(request-target) host date digest\",signature=\"%s\"", activity.Actor.PublicKey.Id, encSig)

			req.Header.Set("Content-Type", config.ActivityStreams)
			req.Header.Set("Date", date)
			req.Header.Set("Digest", digest)
			req.Header.Set("Signature", signature)
			req.Host = instance

			resp, err := util.RouteProxy(req)

			if err != nil {
				try += 1
				continue
			}

			resp.Body.Close()
			status = resp.StatusCode
			try += 1
		}

		return nil

	}(*activity.Actor, activity)

	return util.MakeError(nil, "MakeRequestOutbox")
}
