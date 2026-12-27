package activitypub

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"testing"
)

func TestSignatureRoundTripThroughParser(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	pubPem := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))

	actorID := "http://127.0.0.1:3030/actors/alice"
	keyID := actorID + "#main-key"

	signingString := "(request-target): post /fedi/inbox\nhost: 127.0.0.1:3010\ndate: Sat, 26 Dec 2026 22:33:35 UTC\ndigest: SHA-256=abc="

	hashed := sha256.Sum256([]byte(signingString))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hashed[:])
	if err != nil {
		t.Fatal(err)
	}

	header := fmt.Sprintf("keyId=%q,headers=%q,signature=%q", keyID, "(request-target) host date digest", base64.StdEncoding.EncodeToString(sig))

	parsed := ParseHeaderSignature(header)

	if parsed.KeyId != keyID {
		t.Fatalf("keyId parsed as %q", parsed.KeyId)
	}

	var actor Actor
	actor.Id = actorID
	actor.PublicKey.Id = keyID
	actor.PublicKey.PublicKeyPem = pubPem

	if err := actor.Verify(parsed.Signature, signingString); err != nil {
		t.Fatalf("round trip verify failed: %v (headers=%v)", err, parsed.Headers)
	}
}
