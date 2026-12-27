package activitypub

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"testing"
)

func TestHttpSignatureFormatInteroperable(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	pubDer, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}

	pubPem := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDer}))

	body := []byte(`{"type":"Follow","actor":"https://fchan.example/actor/1","object":"https://mitra.example/actors/alice"}`)
	digest := "SHA-256=" + DigestBody(body)
	signingString := "(request-target): post /actors/alice/inbox\nhost: mitra.example\ndate: Fri, 01 Jan 2021 00:00:00 GMT\ndigest: " + digest

	hashed := sha256.Sum256([]byte(signingString))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hashed[:])
	if err != nil {
		t.Fatal(err)
	}

	header := "keyId=\"https://fchan.example/actor/1#main-key\",headers=\"(request-target) host date digest\",signature=\"" + base64.StdEncoding.EncodeToString(sig) + "\""

	parsed := ParseHeaderSignature(header)

	if parsed.KeyId != "https://fchan.example/actor/1#main-key" {
		t.Fatalf("keyId parse failed: %q", parsed.KeyId)
	}

	if len(parsed.Headers) != 4 || parsed.Headers[3] != "digest" {
		t.Fatalf("headers parse failed: %v", parsed.Headers)
	}

	actor := Actor{Id: "https://fchan.example/actor/1"}
	actor.PublicKey.PublicKeyPem = pubPem

	if err := actor.Verify(parsed.Signature, signingString); err != nil {
		t.Fatalf("signature in our outgoing format must verify with standard RSA: %v", err)
	}

	last := signingString[len(signingString)-1]
	repl := byte('a')
	if last == 'a' {
		repl = 'b'
	}

	tampered := signingString[:len(signingString)-1] + string(repl)

	if err := actor.Verify(parsed.Signature, tampered); err == nil {
		t.Fatal("tampered digest must fail verification")
	}
}

func TestNormalizationEdges(t *testing.T) {
	doc := `{
	  "type":"Note",
	  "id":"https://ex.social/n/1",
	  "actor":{"type":"Person","id":"https://ex.social/u/a"},
	  "to":"https://www.w3.org/ns/activitystreams#Public",
	  "cc":"https://ex.social/u/a/followers",
	  "inReplyTo":{"id":"https://ex.social/n/0","type":"Note"},
	  "audience":["https://ex.social/u/community","https://ex.social/u/other"],
	  "icon":{"type":"Image","mediaType":"image/png","url":"https://ex.social/i.png"},
	  "tag":"mention"
	}`

	var obj ObjectBase
	if err := json.Unmarshal([]byte(doc), &obj); err != nil {
		t.Fatal(err)
	}

	if obj.Actor != "https://ex.social/u/a" {
		t.Fatalf("object actor not reduced to IRI: %q", obj.Actor)
	}

	if len(obj.To) != 1 || obj.To[0] != "https://www.w3.org/ns/activitystreams#Public" {
		t.Fatalf("single to not wrapped: %v", obj.To)
	}

	if len(obj.Cc) != 1 || obj.Cc[0] != "https://ex.social/u/a/followers" {
		t.Fatalf("single cc not wrapped: %v", obj.Cc)
	}

	if len(obj.InReplyTo) != 1 || obj.InReplyTo[0].Id != "https://ex.social/n/0" {
		t.Fatalf("object inReplyTo not wrapped: %v", obj.InReplyTo)
	}

	if obj.Audience != "https://ex.social/u/community" {
		t.Fatalf("array audience not reduced to first: %q", obj.Audience)
	}

	if obj.Icon != "https://ex.social/i.png" {
		t.Fatalf("icon object not reduced to href: %q", obj.Icon)
	}

	if len(obj.Tag) != 1 || obj.Tag[0].Name != "mention" {
		t.Fatalf("string tag not wrapped: %v", obj.Tag)
	}
}

func TestDigestBodyStable(t *testing.T) {
	body := []byte("hello")

	got := DigestBody(body)
	if len(got) == 0 {
		t.Fatal("empty digest")
	}

	if got != DigestBody([]byte("hello")) {
		t.Fatal("digest not stable")
	}

	if got == DigestBody([]byte("hellp")) {
		t.Fatal("digest collision on different bodies")
	}
}
