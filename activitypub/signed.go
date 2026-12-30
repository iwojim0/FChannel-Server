package activitypub

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
)

var signedGetActorCache Actor

func DoSignedAPGet(req *http.Request) (*http.Response, error) {
	return DoSignedAPGetWith(req, nil)
}

func DoSignedAPGetWith(req *http.Request, preferred *Actor) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("nil request")
	}

	if err := validateOutboundAPRequest(req); err != nil {
		return nil, util.MakeError(err, "DoSignedAPGetWith")
	}

	signer := signingActorFor(preferred)
	if signer.Id == "" || signer.PublicKey.Id == "" {
		return doHardenedAPGet(req, nil)
	}

	resp, err := doHardenedAPGet(req, func(next *http.Request) error {
		return signAPGetRequest(next, signer)
	})
	if err == nil {
		return resp, nil
	}

	if isRequestSignatureError(err) {
		if signer.Id == signedGetActorCache.Id {
			signedGetActorCache = Actor{}
		}

		req.Header.Del("Authorization")
		req.Header.Del("Signature")

		return doHardenedAPGet(req, nil)
	}

	return resp, err
}

func doHardenedAPGet(req *http.Request, resign func(*http.Request) error) (*http.Response, error) {
	if err := validateOutboundAPRequest(req); err != nil {
		return nil, util.MakeError(err, "doHardenedAPGet")
	}

	if resign != nil {
		if err := resign(req); err != nil {
			return nil, err
		}
	}

	return hardenedAPClient(req, resign).Do(req)
}

func isRequestSignatureError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "signAPGetRequest")
}

func signingActorFor(preferred *Actor) Actor {
	if preferred != nil && preferred.Id != "" && config.DB != nil {
		if dbActor, err := GetActorFromDB(preferred.Id); err == nil && dbActor.PublicKey.Id != "" {
			return dbActor
		}
	}

	return localSigningActor()
}

func localSigningActor() Actor {
	if signedGetActorCache.Id != "" && signedGetActorCache.PublicKey.Id != "" {
		return signedGetActorCache
	}

	if config.DB == nil {
		return Actor{}
	}

	for _, id := range []string{config.Domain, config.Domain + "/" + config.InstanceName} {
		if actor, err := GetActorFromDB(id); err == nil && actor.PublicKey.Id != "" {
			signedGetActorCache = actor
			return actor
		}
	}

	if actor, err := GetActorByNameFromDB(config.InstanceName); err == nil && actor.PublicKey.Id != "" {
		signedGetActorCache = actor
		return actor
	}

	if boards, err := GetBoards(); err == nil {
		for _, board := range boards {
			if board.Id == "" {
				continue
			}

			if actor, err := GetActorFromDB(board.Id); err == nil && actor.PublicKey.Id != "" {
				signedGetActorCache = actor
				return actor
			}
		}
	}

	return Actor{}
}

func signAPGetRequest(req *http.Request, signer Actor) error {
	return signAPGetRequestWith(req, signer, signer.ActivitySign)
}

func signAPGetRequestWith(req *http.Request, signer Actor, sign func(string) (string, error)) error {
	if req == nil {
		return errors.New("missing request")
	}

	if signer.Id == "" || signer.PublicKey.Id == "" {
		return nil
	}

	if req.URL == nil {
		return errors.New("missing request URL")
	}

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}

	if host == "" {
		return errors.New("missing request host")
	}

	req.Host = host

	date := SignatureDate()
	target := req.URL.RequestURI()

	req.Header.Set("Date", date)

	sig := fmt.Sprintf("(request-target): %s %s\nhost: %s\ndate: %s", strings.ToLower(req.Method), target, host, date)

	if sign == nil {
		return errors.New("missing signing function")
	}

	encSig, err := sign(sig)
	if err != nil {
		return util.MakeError(err, "signAPGetRequest")
	}

	params := fmt.Sprintf("keyId=%q,headers=%q,signature=%q", signer.PublicKey.Id, "(request-target) host date", encSig)

	req.Header.Set("Authorization", "Signature "+params)
	req.Header.Set("Signature", params)

	if config.ApDebug {
		config.Log.Printf("APDEBUG signed GET %s %s keyId=%q", strings.ToUpper(req.Method), target, signer.PublicKey.Id)
	}

	return nil
}
