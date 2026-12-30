package activitypub

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
)

type Webfinger struct {
	Subject string          `json:"subject,omitempty"`
	Links   []WebfingerLink `json:"links,omitempty"`
}

type WebfingerLink struct {
	Rel  string `json:"rel,omitempty"`
	Type string `json:"type,omitempty"`
	Href string `json:"href,omitempty"`
}

func GetActor(id string) (Actor, error) {
	var respActor Actor

	if id == "" {
		return respActor, nil
	}

	actor, instance := GetActorAndInstance(id)

	if ActorCache[actor+"@"+instance].Id != "" {
		respActor = ActorCache[actor+"@"+instance]
		return respActor, nil
	}

	req, err := http.NewRequest("GET", strings.TrimSpace(id), nil)
	if err != nil {
		return respActor, util.MakeError(err, "GetActor")
	}

	req.Header.Set("Accept", config.ActivityStreams)

	resp, err := DoSignedAPGet(req)

	if err != nil {
		return respActor, util.MakeError(err, "GetActor")
	}

	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return respActor, util.MakeError(errors.New("unexpected status "+resp.Status), "GetActor")
	}

	body, err := readHardenedAPBody(resp)
	if err != nil {
		return respActor, util.MakeError(err, "GetActor")
	}

	if err := verifyHardenedAPContentType(resp); err != nil {
		return respActor, util.MakeError(err, "GetActor")
	}

	if err := verifyFetchedAPID(body, resp.Request.URL.String()); err != nil {
		return respActor, util.MakeError(err, "GetActor")
	}

	if err := json.Unmarshal(body, &respActor); err != nil {
		return respActor, util.MakeError(err, "GetActor")
	}

	ActorCache[actor+"@"+instance] = respActor

	return respActor, nil
}

// IsActorDocument reports whether a fetched document describes an actor we can
// actually deliver to. Mastodon and Mitra serve a bare Note at a post IRI, and
// that document carries an "id" but no inbox: accepting it as an actor sent
// every reply to a federated post to "<note IRI>/inbox", which answers 404.
func (actor Actor) IsActorDocument() bool {
	return actor.Id != "" && (actor.Inbox != "" || actor.PublicKey.Id != "")
}

// ResolveAuthor returns the actor IRI that has to receive a reply to the object
// served at id. Legacy FChannel and Mastodon/Mitra actors answer with an actor
// document, but a post IRI on a standard server is a Note whose author only
// lives in "attributedTo", and webfinger can not resolve a post IRI at all.
func ResolveAuthor(id string) (string, error) {
	// The author of a note we already imported is stored with it. Reading it
	// from there keeps answering a federated post independent of the peer:
	// re-fetching over Tor can stall the submission for seconds or time out,
	// and then the reply is addressed to nobody.
	if author, err := cachedAuthor(id); err == nil {
		return author, nil
	}

	if obj, err := FetchObject(id); err == nil {
		if obj.AttributedTo != "" {
			return obj.AttributedTo, nil
		}

		if obj.Actor != "" {
			return obj.Actor, nil
		}
	}

	actor, err := FingerActor(id)
	if err != nil {
		return "", util.MakeError(err, "ResolveAuthor")
	}

	if !actor.IsActorDocument() {
		return "", util.MakeError(errors.New("no actor document served for "+id), "ResolveAuthor")
	}

	return actor.Id, nil
}

// cachedAuthor returns the author stored for an object we have already seen.
// Local rows keep the poster's nickname in that column, so only an absolute IRI
// counts as an addressable author.
func cachedAuthor(id string) (string, error) {
	var author string

	query := `select x.attributedto from (select attributedto from activitystream where id=$1 union select attributedto from cacheactivitystream where id=$1) as x ` +
		`where x.attributedto like 'http://%' or x.attributedto like 'https://%' limit 1`

	if err := config.DB.QueryRow(query, id).Scan(&author); err != nil {
		return "", util.MakeError(err, "cachedAuthor")
	}

	return author, nil
}

// looks for actor with pattern of board@instance
func FingerActor(path string) (Actor, error) {
	var nActor Actor

	actor, instance := GetActorAndInstance(path)

	if actor == "" && instance == "" {
		return nActor, nil
	}

	cacheKey := actor + "@" + instance

	if ActorCache[cacheKey].Id != "" {
		return ActorCache[cacheKey], nil
	}

	// AP-native resolution: when we already hold a full actor IRI, dereference
	// it directly. Mastodon, Mitra and FChannel all serve the actor document at
	// its id with an application/activity+json content negotiation, so there is
	// no need to derive a synthetic acct and round-trip the webfinger endpoint.
	if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		if direct, err := GetActor(path); err == nil && direct.Id != "" && direct.IsActorDocument() {
			return direct, nil
		}

		if config.ApDebug {
			config.Log.Printf("APDEBUG direct actor fetch failed for %s, falling back to webfinger", path)
		}
	}

	resp, err := FingerRequest(actor, instance)
	if err != nil {
		return nActor, util.MakeError(err, "FingerActor finger request")
	}

	if resp != nil && resp.StatusCode == 200 {
		defer resp.Body.Close()

		body, err := readHardenedAPBody(resp)
		if err != nil {
			return nActor, util.MakeError(err, "FingerActor read resp")
		}

		if err := verifyFetchedAPID(body, resp.Request.URL.String()); err != nil {
			return nActor, util.MakeError(err, "FingerActor actor id")
		}

		if err := json.Unmarshal(body, &nActor); err != nil {
			return nActor, util.MakeError(err, "FingerActor unmarshal")
		}

		ActorCache[cacheKey] = nActor
	}

	return nActor, nil
}

func FingerRequest(actor string, instance string) (*http.Response, error) {
	acct := "acct:" + actor + "@" + instance
	query := url.QueryEscape(acct)

	var resp *http.Response
	var lastErr error

	for _, scheme := range []string{"https", "http"} {
		req, err := http.NewRequest("GET", scheme+"://"+instance+"/.well-known/webfinger?resource="+query, nil)
		if err != nil {
			return nil, util.MakeError(err, "FingerRequest")
		}

		resp, lastErr = DoSignedAPGet(req)

		if lastErr != nil {
			continue
		}

		if resp.StatusCode == 200 {
			break
		}

		lastErr = errors.New("webfinger status " + resp.Status)
		resp.Body.Close()
		resp = nil
	}

	if resp == nil {
		if lastErr == nil {
			lastErr = errors.New("webfinger lookup failed")
		}

		return nil, util.MakeError(lastErr, "FingerRequest")
	}

	var finger Webfinger

	if err := verifyHardenedAPContentType(resp); err != nil {
		resp.Body.Close()
		return nil, util.MakeError(err, "FingerRequest")
	}

	body, err := readHardenedAPBody(resp)
	resp.Body.Close()

	if err != nil {
		return nil, util.MakeError(err, "FingerRequest")
	}

	if err := json.Unmarshal(body, &finger); err != nil {
		return nil, util.MakeError(err, "FingerRequest")
	}

	href := ""

	for _, e := range finger.Links {
		if e.Rel != "" && e.Rel != "self" {
			continue
		}

		if e.Type == "application/activity+json" || strings.HasPrefix(e.Type, "application/ld+json") {
			href = e.Href
			break
		}
	}

	if href == "" {
		return nil, util.MakeError(errors.New("no activitypub self link for "+acct), "FingerRequest")
	}

	req, err := http.NewRequest("GET", href, nil)
	if err != nil {
		return nil, util.MakeError(err, "FingerRequest")
	}

	req.Header.Set("Accept", config.ActivityStreams)

	resp, err = DoSignedAPGet(req)
	if err != nil {
		return resp, util.MakeError(err, "FingerRequest")
	}

	if err := verifyHardenedAPContentType(resp); err != nil {
		resp.Body.Close()
		return nil, util.MakeError(err, "FingerRequest")
	}

	return resp, nil
}

func AddInstanceToIndexDB(actor string) error {
	// TODO: completely disabling this until it is actually reasonable to turn it on
	// only actually allow this when it more or less works, i.e. can post, make threads, manage boards, etc
	return nil

	//sleep to be sure the webserver is fully initialized
	//before making finger request
	time.Sleep(15 * time.Second)

	nActor, err := FingerActor(actor)
	if err != nil {
		return util.MakeError(err, "IsValidActor")
	}

	if nActor.Id == "" {
		return nil
	}

	// TODO: maybe allow different indexes?
	reqActivity := Activity{Id: "https://fchan.xyz/followers"}
	followers, err := reqActivity.GetCollection()
	if err != nil {
		return util.MakeError(err, "IsValidActor")
	}

	var alreadyIndex = false
	for _, e := range followers.Entries() {
		if e.Id == nActor.Id {
			alreadyIndex = true
		}
	}

	if !alreadyIndex {
		actor := Actor{Id: "https://fchan.xyz"}
		return actor.AddFollower(nActor.Id)
	}

	return nil
}
