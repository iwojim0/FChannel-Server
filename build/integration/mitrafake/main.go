package main

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// mitrafake emulates a Mitra-style remote actor. It serves webfinger, an
// actor document and nodeinfo (software.name=Mitra), sends a Follow in the
// standard shape (array @context, actor/object as IRI strings) with a
// detached RSA HTTP signature, then strictly verifies the detached signature
// of everything delivered to its inbox the way Mitra's authentication layer
// does: IMF-fixdate with a literal GMT/numeric offset (chrono's
// parse_from_rfc2822 rejects Go's "UTC"), Cavage signing-string
// reconstruction, digest comparison and keyId==publicKey.id. After a
// verified Accept arrives it sends a standard Undo and requires a 200.
//
// Usage (inside the builder container, onebox running):
//   ./mitrafake-bin -or positional http://127.0.0.1:3010/fedi

var (
	key      *rsa.PrivateKey
	pubPem   string
	actorID  string
	acctName string
	inbox    string
	keyID    string

	stateMu        sync.Mutex
	verifiedAccept int
	rejectedInbox  int
	incomingCreate int
	strictFail     int
	lastCreateID   string

	// The object IRI of the note we replied into a local thread; an answer
	// from the board must be addressed to us, not to the note IRI.
	replyTarget   string
	replyAuthorOK int

	// Answer that came through the board form (POST <actor>/outbox with the note
	// quoted in the comment), which used to die in ObjectFromForm on a webfinger
	// 404 for the note IRI and deliver nothing at all.
	formReplyOK int

	// Board answers that carry a proper Mention tag and visible mention markup.
	// Mastodon/Pleroma-style servers may accept addressing-only deliveries but
	// do not surface them as replies/mentions without this AS2 mention shape.
	replyMentionOK int
	formMentionOK  int

	// Board answers that expose the quoted object through an AS2 Link tag, the
	// outbound shape FEP-e232 readers expect for ">>IRI" quote links.
	replyLinkOK int
	formLinkOK  int

	// Board deliveries whose Note carried paragraph markup: FChannel must
	// export its plain-text content as HTML for Mastodon/Mitra readers.
	contentHTML int

	keyCacheMu sync.Mutex
	keyCache   = make(map[string]*rsa.PublicKey)

	boardTarget string
)

func init() {
	acctName = fmt.Sprintf("alice%d", time.Now().Unix())
	actorID = "http://127.0.0.1:3030/actors/" + acctName
	inbox = actorID + "/inbox"
	keyID = actorID + "#main-key"
}

// longIRISuffix pads generated ids the way Mitra's onion hostnames do: its
// object and media IRIs are UUID-derived and regularly exceed 100 characters
// ("http://<28-char onion>/objects/<uuid>" is 114), which the historic
// varchar(100) columns rejected while the inbox still answered 200.
const longIRISuffix = "-0000000000111111111122222222223333333333"

func longIRI(prefix string) string {
	buf := make([]byte, 18)

	if _, err := rand.Read(buf); err != nil {
		log.Fatal(err)
	}

	return prefix + fmt.Sprintf("%x", buf) + longIRISuffix
}

var (
	servedObjectsMu sync.Mutex
	servedObjects   = make(map[string]string)
)

func main() {
	target := os.Args[1]
	boardTarget = target

	var err error
	key, err = rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		log.Fatal(err)
	}

	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	pubPem = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))

	go serve()
	time.Sleep(500 * time.Millisecond)

	if err := sendFollow(target); err != nil {
		log.Fatal("FAIL: ", err)
	}

	log.Println("follow POST accepted; waiting for a verified Accept round trip")

	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		stateMu.Lock()
		accepts := verifiedAccept
		rejects := rejectedInbox
		stateMu.Unlock()

		if accepts > 0 {
			break
		}

		if rejects > 0 {
			time.Sleep(2 * time.Second)

			stateMu.Lock()
			accepts = verifiedAccept
			stateMu.Unlock()

			if accepts == 0 {
				log.Fatal("FAIL: inbox rejected the answer (see MITRAAUTH lines)")
			}

			break
		}

		time.Sleep(500 * time.Millisecond)
	}

	stateMu.Lock()
	accepts := verifiedAccept
	stateMu.Unlock()

	if accepts == 0 {
		log.Fatal("FAIL: no verified Accept arrived at the remote inbox")
	}

	// Outbound direction: the harness (mitraflow.sh) triggers a board post
	// with driver-bin while we are still a follower. We then assert the
	// delivered Create is public (the strict inbox handler rejects a
	// non-#Public object) AND that fetching the post's object IRI yields a
	// document whose top-level id matches — the apx fetch verification Mitra
	// performs while importing our thread.
	postsBefore := incomingCreateCount()

	log.Println("waiting for a board-post Create delivery (driver triggers it)")

	deadline = time.Now().Add(40 * time.Second)
	ourCreate := ""

	for time.Now().Before(deadline) {
		stateMu.Lock()
		grew := incomingCreate > postsBefore
		if grew {
			ourCreate = lastCreateID
		}
		stateMu.Unlock()

		if grew && ourCreate != "" {
			break
		}

		time.Sleep(500 * time.Millisecond)
	}

	if ourCreate == "" {
		log.Fatal("FAIL: no delivered Create for the board post reached our inbox")
	}

	stateMu.Lock()
	strictNow := strictFail
	stateMu.Unlock()

	if strictNow > 0 {
		log.Fatal("FAIL: delivered Create rejected by strict apx-style checks (see MITRASTRICT lines)")
	}

	fetchedID, docType, err := fetchObjectIRI(ourCreate)

	if err != nil {
		log.Printf("FAIL: GET %s: %v", ourCreate, err)
		log.Fatal("FAIL: object IRI not fetchable as AP (Mitra importer would answer \"invalid URL\")")
	}

	if fetchedID != ourCreate {
		log.Fatalf("FAIL: GET %s served id=%q — apx verify_fetched_object rejects the mismatch", ourCreate, fetchedID)
	}

	if docType != "Note" {
		log.Fatalf("FAIL: GET %s served type=%q (want Note)", ourCreate, docType)
	}

	log.Printf("OBJECT_IRI_OK %s", ourCreate)

	if err := checkOutboxActivities(target); err != nil {
		log.Fatal("FAIL: ", err)
	}

	log.Println("OUTBOX_OK")

	// Inbound thread reply, still while we are a follower: the board must
	// store a Note whose id/media IRI is longer than its historic
	// varchar(100) columns and must show it under the replied post.
	replyStatus, replyID, err := sendReplyCreate(target, ourCreate)
	if err != nil {
		log.Fatal("FAIL: ", err)
	}

	log.Printf("REPLY_ID %s", replyID)
	log.Printf("REPLY_STATUS=%d", replyStatus)

	if replyStatus < 200 || replyStatus >= 300 {
		log.Fatalf("FAIL: board rejected a standard reply Create with %d (inReplyTo=%s)", replyStatus, ourCreate)
	}

	stateMu.Lock()
	replyTarget = replyID
	stateMu.Unlock()

	status, err := sendUndo(target)
	if err != nil {
		log.Fatal("FAIL: ", err)
	}

	log.Printf("UNDO_STATUS=%d", status)

	if status < 200 || status >= 300 {
		log.Fatal("FAIL: Undo was not accepted")
	}

	time.Sleep(2 * time.Second)
	createStatus, err := sendCreate(target)
	if err != nil {
		log.Fatal("FAIL: ", err)
	}

	log.Printf("CREATE_STATUS=%d", createStatus)

	if createStatus < 200 || createStatus >= 300 {
		log.Fatalf("FAIL: board rejected a standard Create with %d (must accept audience addresses)", createStatus)
	}

	actorCreateStatus, err := sendCreateWithActor(target)
	if err != nil {
		log.Fatal("FAIL: ", err)
	}

	log.Printf("CREATE_ACTOR_STATUS=%d", actorCreateStatus)

	if actorCreateStatus < 200 || actorCreateStatus >= 300 {
		log.Fatalf("FAIL: board rejected a standard Create whose Note carries an actor with %d", actorCreateStatus)
	}

	// Watch the delivery loop past its first retry tick (sleep + one minute)
	// to prove the 202 above stopped the retries.
	log.Println("watching for duplicate deliveries (~70s)")

	for i := 0; i < 7; i++ {
		time.Sleep(10 * time.Second)

		stateMu.Lock()
		current := verifiedAccept
		stateMu.Unlock()

		log.Printf("t+%ds verifiedAccept=%d", 10*(i+1), current)
	}

	// The harness posts the answer to our note while we are still running;
	// give the delivery loop a moment before judging.
	deadline = time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		stateMu.Lock()
		answered := replyAuthorOK
		formed := formReplyOK
		mentions := replyMentionOK
		formedMentions := formMentionOK
		links := replyLinkOK
		formedLinks := formLinkOK
		stateMu.Unlock()

		if answered > 0 && formed > 0 && mentions > 0 && formedMentions > 0 && links > 0 && formedLinks > 0 {
			break
		}

		time.Sleep(2 * time.Second)
	}

	stateMu.Lock()
	total := verifiedAccept
	rejects := rejectedInbox
	strict := strictFail
	answered := replyAuthorOK
	markup := contentHTML
	formed := formReplyOK
	mentions := replyMentionOK
	formedMentions := formMentionOK
	links := replyLinkOK
	formedLinks := formLinkOK
	stateMu.Unlock()

	log.Printf("VERIFIED_ACCEPT=%d REJECTED_INBOX=%d STRICT_FAIL=%d REPLY_AUTHOR_OK=%d REPLY_MENTION_OK=%d REPLY_LINK_OK=%d CONTENT_HTML=%d FORM_REPLY=%d FORM_MENTION_OK=%d FORM_LINK_OK=%d",
		total, rejects, strict, answered, mentions, links, markup, formed, formedMentions, formedLinks)

	if total != 1 {
		log.Fatalf("FAIL: %d duplicate Accept deliveries — the delivery loop does not treat 202 as success", total)
	}

	if strict > 0 {
		log.Fatalf("FAIL: %d incoming activities failed strict apx deserialization checks", strict)
	}

	if answered == 0 {
		log.Fatal("FAIL: the board answered our note without addressing us (see REPLY_AUTHOR lines)")
	}

	if mentions == 0 {
		log.Fatal("FAIL: the board answered our note without a Mention tag/markup (see REPLY_MENTION lines)")
	}

	if links == 0 {
		log.Fatal("FAIL: the board answered our note without an AP Link quote tag (see REPLY_LINK lines)")
	}

	if formed == 0 {
		log.Fatal("FAIL: no answer arrived through the board form (see FORM_REPLY lines)")
	}

	if formedMentions == 0 {
		log.Fatal("FAIL: the form answer reached the peer without a Mention tag/markup (see REPLY_MENTION lines)")
	}

	if formedLinks == 0 {
		log.Fatal("FAIL: the form answer reached the peer without an AP Link quote tag (see REPLY_LINK lines)")
	}

	if markup == 0 {
		log.Fatal("FAIL: no board delivery carried paragraph markup (Mitra readers would see one collapsed line)")
	}

	log.Println("PASS")
}

func serve() {
	mux := http.NewServeMux()

	mux.HandleFunc("/.well-known/webfinger", func(w http.ResponseWriter, r *http.Request) {
		if os.Getenv("WEBFINGER_503") != "" {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				w.WriteHeader(503)
				return
			}

			conn.Write([]byte("HTTP/1.1 503 Forwarding failure\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
			conn.Close()
			return
		}

		resource := r.URL.Query().Get("resource")
		if resource != "" && resource != "acct:"+acctName+"@127.0.0.1:3030" {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "application/jrd+json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"subject": "acct:" + acctName + "@127.0.0.1:3030",
			"links": []map[string]string{
				{"rel": "self", "type": "application/activity+json", "href": actorID},
			},
		})
	})

	mux.HandleFunc("/.well-known/nodeinfo", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"links": []map[string]string{
				{
					"rel":  "http://nodeinfo.diaspora.software/ns/schema/2.0",
					"href": "http://127.0.0.1:3030/nodeinfo/2.0.json",
				},
			},
		})
	})

	mux.HandleFunc("/nodeinfo/2.0.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"version":  "2.0",
			"software": map[string]string{"name": "Mitra", "version": "1.0.0"},
			"protocols": []string{"activitypub"},
		})
	})

	mux.HandleFunc("/actors/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			serveInbox(w, r)
			return
		}

		if r.URL.Path == "/actors/"+acctName || r.URL.Path == "/actors/"+acctName+"/followers" {
			if !requireGETSignature(w, r) {
				return
			}
		}

		if r.URL.Path == "/actors/"+acctName+"/followers" {
			// Mitra serves the social graph only as a count: an empty
			// OrderedCollection without items, and 403 for ?page. The
			// board must cache our Create without ever finding itself
			// in this (always empty) list.
			w.Header().Set("Content-Type", "application/activity+json")
			json.NewEncoder(w).Encode(map[string]interface{}{
				"@context":   "https://www.w3.org/ns/activitystreams",
				"type":       "OrderedCollection",
				"id":         actorID + "/followers",
				"totalItems": 1,
			})
			return
		}

		if r.URL.Path != "/actors/"+acctName {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "application/activity+json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"@context": []interface{}{
				"https://www.w3.org/ns/activitystreams",
				"https://w3id.org/security/v1",
			},
			"type":              "Person",
			"id":                actorID,
			"preferredUsername": acctName,
			"inbox":             inbox,
			"outbox":            actorID + "/outbox",
			"following":         actorID + "/following",
			"followers":         actorID + "/followers",
			"publicKey": map[string]string{
				"id":           keyID,
				"owner":        actorID,
				"publicKeyPem": pubPem,
			},
		})
	})

	mux.HandleFunc("/objects/", func(w http.ResponseWriter, r *http.Request) {
		if !requireGETSignature(w, r) {
			return
		}

		id := "http://127.0.0.1:3030" + r.URL.Path

		servedObjectsMu.Lock()
		content, known := servedObjects[id]
		servedObjectsMu.Unlock()

		if !known {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "application/activity+json")
		json.NewEncoder(w).Encode(map[string]interface{}{
			"@context":     []string{"https://www.w3.org/ns/activitystreams"},
			"type":         "Note",
			"id":           id,
			"attributedTo": actorID,
			"content":      content,
			"to":           []string{"https://www.w3.org/ns/activitystreams#Public"},
		})
	})

	log.Fatal(http.ListenAndServe("127.0.0.1:3030", mux))
}

func requireGETSignature(w http.ResponseWriter, r *http.Request) bool {
	if os.Getenv("STRICT_GET_SIGNATURE") == "" {
		return true
	}

	if err := verifyLikeMitra(r, nil); err != nil {
		stateMu.Lock()
		rejectedInbox++
		stateMu.Unlock()

		w.Header().Set("WWW-Authenticate", "Signature")
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return false
	}

	log.Printf("GET_SIGNATURE_OK %s %s", r.Method, r.URL.RequestURI())

	return true
}

func cavageSignatureHeader(r *http.Request) string {
	if sig := r.Header.Get("Signature"); sig != "" {
		return sig
	}

	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(auth), "signature ") {
		return strings.TrimSpace(auth[len("signature "):])
	}

	return ""
}

// serveInbox verifies a delivered activity the way Mitra's
// mitra_activitypub::authentication does; any failure answers 401 with the
// same shape of error Mitra logs.
func serveInbox(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)

	if err := verifyLikeMitra(r, body); err != nil {
		stateMu.Lock()
		rejectedInbox++
		stateMu.Unlock()

		log.Printf("MITRAAUTH authentication error: %v (body: %s)", err, truncate(body))
		http.Error(w, `{"error":"`+err.Error()+`"}`, 401)
		return
	}

	var doc struct {
		Type   string          `json:"type"`
		Object json.RawMessage `json:"object"`
	}

	json.Unmarshal(body, &doc)

	stateMu.Lock()
	if doc.Type == "Accept" {
		verifiedAccept++
	}
	if doc.Type == "Create" {
		incomingCreate++
	}
	stateMu.Unlock()

	if doc.Type == "Create" {
		if problems := strictNoteProblems(doc.Object); problems != nil {
			stateMu.Lock()
			strictFail++
			stateMu.Unlock()

			log.Printf("MITRASTRICT deserialization error: %v (body: %s)", problems, truncate(body))
			http.Error(w, `{"error":"deserialization error: `+problems.Error()+`"}`, 422)
			return
		}

		// Mitra resolves post visibility from the object's own to/cc;
		// a Create whose embedded Note omits #Public lands as a private
		// conversation instead of a public board post.
		var aud struct {
			To        []string        `json:"to"`
			Id        string          `json:"id"`
			Cc        []string        `json:"cc"`
			Aud       []string        `json:"audience"`
			Content   string          `json:"content"`
			InReplyTo string          `json:"inReplyTo"`
			Tag       json.RawMessage `json:"tag"`
		}

		json.Unmarshal(doc.Object, &aud)

		public := false

		for _, group := range [][]string{aud.To, aud.Cc, aud.Aud} {
			for _, a := range group {
				if a == "https://www.w3.org/ns/activitystreams#Public" {
					public = true
				}
			}
		}

		if !public {
			stateMu.Lock()
			strictFail++
			stateMu.Unlock()

			log.Printf("MITRASTRICT visibility error: object.to/cc has no #Public (body: %s)", truncate(body))
			http.Error(w, `{"error":"visibility: object is not public"}`, 422)
			return
		}

		if strings.Contains(aud.Content, "<p>") {
			stateMu.Lock()
			contentHTML++
			stateMu.Unlock()

			log.Printf("CONTENT_HTML_OK %s", aud.Id)
		}

		// An answer to our note has to be addressed to us. Addressing only the
		// note IRI (or the board) makes Mitra's importer treat it as an
		// unrelated public post, and the thread never sees the reply.
		stateMu.Lock()
		target := replyTarget
		stateMu.Unlock()

		if target != "" && aud.InReplyTo == target {
			addressed := false

			for _, group := range [][]string{aud.To, aud.Cc} {
				for _, a := range group {
					if a == actorID {
						addressed = true
					}
				}
			}

			mentioned := hasStandardMention(aud.Tag, actorID) && hasVisibleMention(aud.Content, actorID)
			linked := hasAPLink(aud.Tag, target)

			if addressed {
				stateMu.Lock()
				replyAuthorOK++
				stateMu.Unlock()

				log.Printf("REPLY_AUTHOR_OK %s", aud.Id)
			} else {
				log.Printf("REPLY_AUTHOR_MISSING answer %s is not addressed to %s", aud.Id, actorID)
			}

			if mentioned {
				stateMu.Lock()
				replyMentionOK++
				stateMu.Unlock()

				log.Printf("REPLY_MENTION_OK %s", aud.Id)
			} else {
				log.Printf("REPLY_MENTION_MISSING answer %s has no Mention tag/markup for %s", aud.Id, actorID)
			}

			if linked {
				stateMu.Lock()
				replyLinkOK++
				stateMu.Unlock()

				log.Printf("REPLY_LINK_OK %s", aud.Id)
			} else {
				log.Printf("REPLY_LINK_MISSING answer %s has no AP Link quote tag for %s", aud.Id, target)
			}
		}

		// The answer a reader posts from the thread page (form POST to the actor
		// outbox, note quoted in the comment) has to reach us too, and with the
		// quoted IRI in the content it still has to deserialize like apx reads it.
		if target != "" && aud.InReplyTo == target && strings.Contains(aud.Content, "formreplycheck") {
			if problems := strictNoteProblems(doc.Object); problems != nil {
				stateMu.Lock()
				strictFail++
				stateMu.Unlock()

				log.Printf("MITRASTRICT deserialization error on the form answer: %v (body: %s)", problems, truncate(body))
			}

			formMentioned := hasStandardMention(aud.Tag, actorID) && hasVisibleMention(aud.Content, actorID)
			formLinked := hasAPLink(aud.Tag, target) && hasVisibleQuoteLink(aud.Content, target)

			stateMu.Lock()
			formReplyOK++
			if formMentioned {
				formMentionOK++
			}
			if formLinked {
				formLinkOK++
			}
			stateMu.Unlock()

			log.Printf("FORM_REPLY_OK %s", aud.Id)
		}

		stateMu.Lock()
		lastCreateID = aud.Id
		stateMu.Unlock()
	}

	log.Printf("remote inbox verified %s: %s", doc.Type, truncate(body))
	// Mitra answers accepted inbox deliveries with 202; a delivery loop that
	// only honors 200 turns every post into a retry storm.
	w.WriteHeader(202)
}

// verifyLikeMitra reconstructs the Cavage signing string, enforces the
// rfc2822-parsable Date (literal "UTC" is rejected by chrono), the body
// digest and keyId == publicKey.id, then checks RSA-SHA256.
func verifyLikeMitra(r *http.Request, body []byte) error {
	sigHeader := cavageSignatureHeader(r)
	if sigHeader == "" {
		return fmt.Errorf("missing request signature")
	}

	parts := parseSignatureParams(sigHeader)

	keyId := parts["keyId"]
	if keyId == "" {
		return fmt.Errorf("invalid HTTP signature: invalid header 'keyId': missing")
	}

	// Mitra loads the signer by keyId (fragment stripped), fetches that
	// actor and requires publicKey.id == keyId exactly.
	pub, err := resolveKey(keyId)
	if err != nil {
		return err
	}

	headers := strings.Fields(parts["headers"])
	if len(headers) == 0 {
		return fmt.Errorf("invalid HTTP signature: invalid header 'headers': missing")
	}

	var lines []string

	for _, h := range headers {
		switch strings.ToLower(h) {
		case "(request-target)":
			lines = append(lines, "(request-target): "+strings.ToLower(r.Method)+" "+r.URL.RequestURI())
		case "host":
			lines = append(lines, "host: "+r.Host)
		case "digest":
			lines = append(lines, "digest: "+r.Header.Get("Digest"))
		case "date":
			date := r.Header.Get("Date")

			if _, err := parseRfc2822Strict(date); err != nil {
				return fmt.Errorf("invalid HTTP signature: invalid header 'Date': invalid value")
			}

			lines = append(lines, "date: "+date)
		default:
			lines = append(lines, strings.ToLower(h)+": "+r.Header.Get(http.CanonicalHeaderKey(h)))
		}
	}

	signingString := strings.Join(lines, "\n")

	sig, err := base64.StdEncoding.DecodeString(parts["signature"])
	if err != nil {
		return fmt.Errorf("invalid HTTP signature: invalid header 'signature': invalid base64")
	}

	hashed := sha256.Sum256([]byte(signingString))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, hashed[:], sig); err != nil {
		return fmt.Errorf("invalid HTTP signature: signature verification failed")
	}

	if digest := r.Header.Get("Digest"); digest != "" {
		expected := "SHA-256=" + digestBody(body)
		if !strings.EqualFold(strings.TrimSpace(digest), expected) {
			return fmt.Errorf("invalid HTTP signature: invalid header 'digest': mismatch")
		}
	}

	return nil
}

// parseRfc2822Strict mirrors chrono::DateTime::parse_from_rfc2822: a numeric
// offset or a recognized zone (GMT/UT) is accepted; the literal "UTC" (as
// emitted by Go's time.RFC1123) is not.
func parseRfc2822Strict(value string) (time.Time, error) {
	if t, err := time.Parse("Mon, 02 Jan 2006 15:04:05 -0700", value); err == nil {
		return t, nil
	}

	if t, err := time.Parse("Mon, 02 Jan 2006 15:04:05 GMT", value); err == nil {
		return t, nil
	}

	return time.Time{}, fmt.Errorf("invalid value")
}

// resolveKey mirrors Mitra's signer lookup: the keyId fragment is stripped,
// that actor document is fetched and its publicKey.id must equal keyId
// exactly (the fragment is not interchangeable).
func resolveKey(keyId string) (*rsa.PublicKey, error) {
	if keyId == keyID {
		return &key.PublicKey, nil
	}

	keyCacheMu.Lock()
	defer keyCacheMu.Unlock()

	if pub, ok := keyCache[keyId]; ok {
		return pub, nil
	}

	base := keyId
	if i := strings.LastIndex(base, "#"); i > 0 {
		base = base[:i]
	}

	req, err := http.NewRequest("GET", base, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid HTTP signature: invalid header 'keyId': invalid value")
	}

	req.Header.Set("Accept", "application/activity+json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("invalid HTTP signature: invalid header 'keyId': cannot fetch actor %s", base)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("invalid HTTP signature: invalid header 'keyId': actor %s answered %d", base, resp.StatusCode)
	}

	body, _ := io.ReadAll(resp.Body)

	var actorDoc struct {
		PublicKey struct {
			Id           string `json:"id"`
			PublicKeyPem string `json:"publicKeyPem"`
		} `json:"publicKey"`
	}

	if err := json.Unmarshal(body, &actorDoc); err != nil {
		return nil, fmt.Errorf("invalid HTTP signature: invalid header 'keyId': actor %s is not JSON", base)
	}

	if actorDoc.PublicKey.Id != keyId {
		return nil, fmt.Errorf("invalid HTTP signature: invalid header 'keyId': publicKey.id %q does not match keyId", actorDoc.PublicKey.Id)
	}

	block, _ := pem.Decode([]byte(actorDoc.PublicKey.PublicKeyPem))
	if block == nil {
		return nil, fmt.Errorf("invalid HTTP signature: invalid header 'keyId': publicKeyPem is not PEM")
	}

	pubKey, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("invalid HTTP signature: invalid header 'keyId': public key unreadable")
	}

	rsaPub, ok := pubKey.(*rsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("invalid HTTP signature: invalid header 'keyId': public key is not RSA")
	}

	keyCache[keyId] = rsaPub

	return rsaPub, nil
}

func parseSignatureParams(header string) map[string]string {
	out := make(map[string]string)

	for _, part := range strings.Split(header, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}

		out[strings.TrimSpace(kv[0])] = strings.Trim(strings.TrimSpace(kv[1]), `"`)
	}

	return out
}

func sendFollow(target string) error {
	follow := map[string]interface{}{
		"@context": []interface{}{
			"https://www.w3.org/ns/activitystreams",
			"https://w3id.org/security/v1",
		},
		"type":   "Follow",
		"id":     actorID + "/follow/1",
		"actor":  actorID,
		"object": target,
		// Mastodon/Mitra address the followed actor only via "object" and
		// send "to" to the public/audience, not the local board.
		"to": []string{"https://www.w3.org/ns/activitystreams#Public"},
	}

	return signedPost(target+"/inbox", follow)
}

func sendUndo(target string) (int, error) {
	undo := map[string]interface{}{
		"@context": []interface{}{
			"https://www.w3.org/ns/activitystreams",
			"https://w3id.org/security/v1",
		},
		"type":   "Undo",
		"id":     actorID + "/undo/1",
		"actor":  actorID,
		"object": map[string]interface{}{
			"type":   "Follow",
			"actor":  actorID,
			"object": target,
		},
	}

	return signedPostStatus(target+"/inbox", undo)
}

// sendCreate delivers a Mitra-shaped Create (to: [#Public, board],
// cc: [followers], embedded Note without an "actor" property) to the board
// inbox; the board must accept it with 200 instead of 500.
func sendCreate(target string) (int, error) {
	note := map[string]interface{}{
		"type":         "Note",
		"id":           actorID + "/notes/hello-" + acctName,
		"attributedTo": actorID,
		"content":      "hello from mitrafake",
		"published":    time.Now().UTC().Format(time.RFC3339),
		"to":           []string{"https://www.w3.org/ns/activitystreams#Public", target},
		"cc":           []string{actorID + "/followers"},
	}

	create := map[string]interface{}{
		"@context": []interface{}{
			"https://www.w3.org/ns/activitystreams",
			"https://w3id.org/security/v1",
		},
		"type":   "Create",
		"id":     actorID + "/create/" + acctName,
		"actor":  actorID,
		"to":     []string{"https://www.w3.org/ns/activitystreams#Public", target},
		"cc":     []string{actorID + "/followers"},
		"object": note,
	}

	return signedPostStatus(target+"/inbox", create)
}

// sendCreateWithActor delivers a Pleroma/litepub-shaped Create whose embedded
// Note carries its own "actor" property set to the poster. The board must
// still attribute the cached row to itself, otherwise the feed (which keys on
// the receiving board IRI) drops the post.
func sendCreateWithActor(target string) (int, error) {
	note := map[string]interface{}{
		"type":         "Note",
		"id":           actorID + "/notes/actor-post-" + acctName,
		"actor":        actorID,
		"attributedTo": actorID,
		"content":      "pleroma actor note from mitrafake",
		"published":    time.Now().UTC().Format(time.RFC3339),
		"to":           []string{"https://www.w3.org/ns/activitystreams#Public", target},
		"cc":           []string{actorID + "/followers"},
	}

	create := map[string]interface{}{
		"@context": []interface{}{
			"https://www.w3.org/ns/activitystreams",
			"https://w3id.org/security/v1",
		},
		"type":   "Create",
		"id":     actorID + "/create/actor-" + acctName,
		"actor":  actorID,
		"to":     []string{"https://www.w3.org/ns/activitystreams#Public", target},
		"cc":     []string{actorID + "/followers"},
		"object": note,
	}

	return signedPostStatus(target+"/inbox", create)
}

var apxDocumentTypes = map[string]bool{"Document": true, "Image": true, "Audio": true, "Video": true}

// strictNoteProblems emulates apx's strict deserializer: properties that are
// IRI-or-object (inReplyTo, preview, replies) reject objects without an id,
// and attachments must carry a standard document type.
func strictNoteProblems(raw json.RawMessage) error {
	var obj map[string]interface{}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return fmt.Errorf("object is not a struct")
	}

	return strictWalk(obj)
}

func strictWalk(m map[string]interface{}) error {
	for key, value := range m {
		switch v := value.(type) {
		case map[string]interface{}:
			if key == "inReplyTo" || key == "preview" || key == "replies" {
				if id, ok := v["id"].(string); !ok || id == "" {
					return fmt.Errorf("unexpected value type at %q: object without id", key)
				}
			}

			if key == "attachment" {
				tp, _ := v["type"].(string)
				if !apxDocumentTypes[tp] {
					return fmt.Errorf("unexpected attachment type %q", tp)
				}

				if err := strictAttachmentURL(v); err != nil {
					return err
				}
			}

			if err := strictWalk(v); err != nil {
				return err
			}
		case []interface{}:
			if key == "inReplyTo" {
				// apx types in_reply_to as a single IRI-or-object
				return fmt.Errorf("unexpected value type at %q: array instead of a single IRI", key)
			}

			for _, item := range v {
				sub, ok := item.(map[string]interface{})
				if !ok {
					continue
				}

				if key == "attachment" {
					tp, _ := sub["type"].(string)
					if !apxDocumentTypes[tp] {
						return fmt.Errorf("unexpected attachment type %q", tp)
					}

					if err := strictAttachmentURL(sub); err != nil {
						return err
					}
				}

				if err := strictWalk(sub); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

// strictAttachmentURL mirrors apx's MediaAttachment, which takes the media IRI
// as a required "url" (IRI string or link object). An attachment that only
// carries the legacy "href" is dropped by Mitra with the logged warning
// "invalid attachment (missing field `url`)" and the picture never arrives.
func strictAttachmentURL(m map[string]interface{}) error {
	if mediaHrefPresent(m["url"]) {
		return nil
	}

	return fmt.Errorf("invalid attachment (missing field `url`)")
}

func mediaHrefPresent(v interface{}) bool {
	switch t := v.(type) {
	case string:
		return t != ""
	case map[string]interface{}:
		return mediaHrefPresent(t["href"])
	case []interface{}:
		for _, item := range t {
			if mediaHrefPresent(item) {
				return true
			}
		}
	}

	return false
}

func hasStandardMention(raw json.RawMessage, actor string) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}

	var single map[string]interface{}
	if err := json.Unmarshal(raw, &single); err == nil && isMentionObject(single, actor) {
		return true
	}

	var items []map[string]interface{}
	if err := json.Unmarshal(raw, &items); err == nil {
		for _, item := range items {
			if isMentionObject(item, actor) {
				return true
			}
		}
	}

	return false
}

func isMentionObject(m map[string]interface{}, actor string) bool {
	if m == nil {
		return false
	}

	typ, _ := m["type"].(string)
	href, _ := m["href"].(string)

	return typ == "Mention" && href == actor
}

func hasVisibleMention(content, actor string) bool {
	if content == "" || actor == "" {
		return false
	}

	return strings.Contains(content, `class="u-url mention"`) && strings.Contains(content, `href="`+actor+`"`)
}

func hasAPLink(raw json.RawMessage, href string) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}

	var single map[string]interface{}
	if err := json.Unmarshal(raw, &single); err == nil && isLinkObject(single, href) {
		return true
	}

	var items []map[string]interface{}
	if err := json.Unmarshal(raw, &items); err == nil {
		for _, item := range items {
			if isLinkObject(item, href) {
				return true
			}
		}
	}

	return false
}

func isLinkObject(m map[string]interface{}, href string) bool {
	if m == nil {
		return false
	}

	typ, _ := m["type"].(string)
	itemHref, _ := m["href"].(string)

	return typ == "Link" && itemHref == href
}

func hasVisibleQuoteLink(content, href string) bool {
	if content == "" || href == "" {
		return false
	}

	return strings.Contains(content, `class="quote"`) && strings.Contains(content, `href="`+href+`"`)
}

// sendReplyCreate delivers a Mitra-shaped reply into a local board thread: a
// long UUID-style object IRI (Mitra ids exceed FChannel's historic
// varchar(100)), inReplyTo as a single IRI string and a media attachment whose
// IRI is "url". The board must persist it and answer 200.
func sendReplyCreate(target, parent string) (int, string, error) {
	noteID := longIRI("http://127.0.0.1:3030/objects/")
	mediaID := longIRI("http://127.0.0.1:3030/media/")

	// Mitra delivers HTML: a mention of the answered post (quotable), a mention
	// of the board actor (not quotable) and inline markup that must not reach
	// the board reader literally.
	content := `<p><span class="h-card"><a class="u-url mention" href="` + parent +
		`" rel="noopener">@fedi@127.0.0.1:3010</a> <a class="u-url mention" href="` + target +
		`" rel="noopener">@fedi</a></span></p><p>reply in <em>thread</em> from mitrafake</p>`

	servedObjectsMu.Lock()
	servedObjects[noteID] = content
	servedObjectsMu.Unlock()

	note := map[string]interface{}{
		"type":         "Note",
		"id":           noteID,
		"attributedTo": actorID,
		"inReplyTo":    parent,
		"content":      content,
		"published":    time.Now().UTC().Format(time.RFC3339),
		"to":           []string{"https://www.w3.org/ns/activitystreams#Public", target},
		"cc":           []string{actorID + "/followers"},
		"attachment": []map[string]interface{}{
			{
				"type":      "Document",
				"mediaType": "image/jpeg",
				"name":      "jbo.jpg",
				"url":       mediaID,
			},
		},
	}

	create := map[string]interface{}{
		"@context": []interface{}{
			"https://www.w3.org/ns/activitystreams",
			"https://w3id.org/security/v1",
		},
		"type":   "Create",
		"id":     noteID + "/activity",
		"actor":  actorID,
		"to":     []string{"https://www.w3.org/ns/activitystreams#Public", target},
		"cc":     []string{actorID + "/followers"},
		"object": note,
	}

	status, err := signedPostStatus(target+"/inbox", create)

	return status, noteID, err
}

func incomingCreateCount() int {
	stateMu.Lock()
	defer stateMu.Unlock()

	return incomingCreate
}

// fetchObjectIRI mimics the importer fetch an object IRI must survive: an
// AP-typed GET whose JSON must carry a matching top-level id.
func fetchObjectIRI(id string) (string, string, error) {
	req, err := http.NewRequest("GET", id, nil)
	if err != nil {
		return "", "", err
	}

	req.Header.Set("Accept", "application/activity+json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return "", "", fmt.Errorf("answered %d: %s", resp.StatusCode, truncate(body))
	}

	body, _ := io.ReadAll(resp.Body)

	var doc struct {
		Id           string          `json:"id"`
		Type         string          `json:"type"`
		Actor        json.RawMessage `json:"actor"`
		OrderedItems json.RawMessage `json:"orderedItems"`
		Items        json.RawMessage `json:"items"`
	}

	if err := json.Unmarshal(body, &doc); err != nil {
		return "", "", fmt.Errorf("not JSON: %s", truncate(body))
	}

	if doc.Id == "" {
		return "", "", fmt.Errorf("served document has no top-level id: %s", truncate(body))
	}

	if doc.OrderedItems != nil || doc.Items != nil {
		return "", "", fmt.Errorf("served Note carries orderedItems/items — apx would classify it as a Collection and not render it as a post: %s", truncate(body))
	}

	if doc.Actor != nil {
		return "", "", fmt.Errorf("served Note carries actor — apx would classify it as an Activity and not render it as a post: %s", truncate(body))
	}

	return doc.Id, doc.Type, nil
}

func checkOutboxActivities(actor string) error {
	outbox := actor + "/outbox"

	req, err := http.NewRequest("GET", outbox, nil)
	if err != nil {
		return err
	}

	req.Header.Set("Accept", "application/activity+json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("%s answered %d: %s", outbox, resp.StatusCode, truncate(body))
	}

	body, _ := io.ReadAll(resp.Body)

	var doc map[string]interface{}
	if err := json.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("outbox is not JSON: %s", truncate(body))
	}

	if typ, ok := doc["type"].(string); !ok || (typ != "OrderedCollection" && typ != "Collection") {
		return fmt.Errorf("outbox type=%v want OrderedCollection", doc["type"])
	}

	rawItems, ok := doc["orderedItems"]
	if !ok {
		rawItems, ok = doc["items"]
	}

	if !ok {
		return fmt.Errorf("outbox has no items: %s", truncate(body))
	}

	items, ok := rawItems.([]interface{})
	if !ok || len(items) == 0 {
		return fmt.Errorf("outbox has no activities: %s", truncate(body))
	}

	for _, raw := range items {
		item, ok := raw.(map[string]interface{})
		if !ok {
			return fmt.Errorf("outbox item is not an activity: %v", raw)
		}

		if typ := item["type"]; typ != "Announce" {
			return fmt.Errorf("outbox item type=%v want Announce: %v", typ, item)
		}

		if _, ok := item["actor"].(string); !ok {
			return fmt.Errorf("outbox announce has no actor IRI: %v", item)
		}

		switch obj := item["object"].(type) {
		case string:
			if obj == "" {
				return fmt.Errorf("outbox announce has empty object IRI: %v", item)
			}
		case map[string]interface{}:
			if id, ok := obj["id"].(string); !ok || id == "" {
				return fmt.Errorf("outbox announce object lacks id: %v", item)
			}
		default:
			return fmt.Errorf("outbox announce object is not an IRI: %v", item)
		}
	}

	return nil
}

func signedPost(url string, doc map[string]interface{}) error {
	status, err := signedPostStatus(url, doc)
	if err != nil {
		return err
	}

	if status < 200 || status >= 300 {
		return fmt.Errorf("inbox returned %d", status)
	}

	return nil
}

func signedPostStatus(url string, doc map[string]interface{}) (int, error) {
	body, _ := json.MarshalIndent(doc, "", "  ")

	digest := "SHA-256=" + digestBody(body)

	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}

	req.Header.Set("Content-Type", "application/activity+json")
	req.Header.Set("Host", req.URL.Host)
	req.Header.Set("Digest", digest)
	req.Header.Set("Date", time.Now().UTC().Format(http.TimeFormat))

	headers := []string{"(request-target)", "host", "date", "digest"}

	var parts []string
	for _, h := range headers {
		switch h {
		case "(request-target)":
			parts = append(parts, "(request-target): post "+req.URL.Path)
		case "host":
			parts = append(parts, "host: "+req.URL.Host)
		default:
			parts = append(parts, h+": "+req.Header.Get(http.CanonicalHeaderKey(h)))
		}
	}

	signingString := strings.Join(parts, "\n")

	hashed := sha256.Sum256([]byte(signingString))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hashed[:])
	if err != nil {
		return 0, err
	}

	signature := fmt.Sprintf("keyId=%q,headers=%q,signature=%q", keyID, strings.Join(headers, " "), base64.StdEncoding.EncodeToString(sig))
	req.Header.Set("Signature", signature)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	out, _ := io.ReadAll(resp.Body)
	log.Printf("POST %s -> %d %s", url, resp.StatusCode, truncate(out))

	return resp.StatusCode, nil
}

func digestBody(b []byte) string {
	sum := sha256.Sum256(b)
	return base64.StdEncoding.EncodeToString(sum[:])
}

func truncate(b []byte) string {
	if len(b) > 200 {
		return string(b[:200])
	}
	return string(b)
}
