package activitypub

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
)

// Peer capabilities (software detection) are cached in memory and persisted
// in the "peer" table so that deliveries can choose between the legacy
// FChannel wire format and the standard ActivityPub format.
var (
	peerCacheMu  = sync.RWMutex{}
	peerCache    = make(map[string]string)
	schemeRegexp = regexp.MustCompile(`(https?://)?(www\.)?`)

	// peerDetectBudget bounds the nodeinfo probe. Hidden-service (.onion)
	// peers answer through a SOCKS/HTTP proxy and routinely need well over
	// the old five-second window for two sequential requests.
	peerDetectBudget = 20 * time.Second
)

// GetPeerSoftware returns the detected software for an instance: "fchan",
// "standard" or "" when unknown. Unknown peers are treated as legacy FChannel
// peers to preserve existing federation behavior.
func GetPeerSoftware(instance string) string {
	if instance == "" {
		return ""
	}

	peerCacheMu.RLock()
	software, ok := peerCache[instance]
	peerCacheMu.RUnlock()

	if ok {
		return software
	}

	var stored string
	if err := config.DB.QueryRow(`select software from peer where instance=$1`, instance).Scan(&stored); err == nil {
		peerCacheMu.Lock()
		peerCache[instance] = stored
		peerCacheMu.Unlock()
		return stored
	}

	return ""
}

func StorePeerSoftware(instance string, software string) {
	if instance == "" || software == "" {
		return
	}

	peerCacheMu.Lock()
	peerCache[instance] = software
	peerCacheMu.Unlock()

	if _, err := config.DB.Exec(`insert into peer (instance, software, checked) values ($1, $2, NOW())
		on conflict (instance) do update set software=$2, checked=NOW()`, instance, software); err != nil {
		config.Log.Printf("failed to store peer software for %s: %v", instance, err)
	}
}

// MarkPeerStandard records that the instance hosting the given actor speaks
// the standard ActivityPub dialect, based on an incoming document that only a
// standard implementation could have produced. It is the proxy/onion-friendly
// alternative to the nodeinfo probe: a peer that sends a JSON-LD array
// @context or plain actor IRIs must never be answered with the legacy wire
// format, and it usually cannot be probed synchronously. An instance already
// identified as FChannel keeps its legacy classification.
func MarkPeerStandard(actorID string) {
	_, instance := GetActorAndInstance(actorID)

	if instance == "" || isLocalInstance(instance) {
		return
	}

	software := GetPeerSoftware(instance)

	if software == "fchan" || software == "standard" {
		return
	}

	StorePeerSoftware(instance, "standard")

	if config.ApDebug {
		config.Log.Printf("APDEBUG peer-detect %s -> \"standard\" (inbound standard document)", instance)
	}
}

// UseStandardFormat reports whether outgoing activities addressed to the
// given actor should use the standard ActivityPub representation. Detection
// is resolved synchronously for unknown instances so that a first contact
// with a standard server (which would reject the legacy format) succeeds.
func UseStandardFormat(actorID string) bool {
	if !config.ApStandard {
		return false
	}

	_, instance := GetActorAndInstance(actorID)

	if instance == "" {
		return false
	}

	return EnsurePeerSoftware(actorID) == "standard"
}

// EnsurePeerSoftware detects and stores the software of the instance hosting
// the given actor. Detection is best-effort with a time budget so it cannot
// stall deliveries.
func EnsurePeerSoftware(actorID string) string {
	_, instance := GetActorAndInstance(actorID)

	if instance == "" {
		return ""
	}

	if isLocalInstance(instance) {
		return "fchan"
	}

	if software := GetPeerSoftware(instance); software != "" {
		return software
	}

	software := detectSoftwareWithTimeout(instance, peerDetectBudget)
	StorePeerSoftware(instance, software)

	if config.ApDebug {
		config.Log.Printf("APDEBUG peer-detect %s -> %q", instance, software)
	}

	return software
}

func isLocalInstance(instance string) bool {
	return stripScheme(instance) == stripScheme(config.Domain)
}

func stripScheme(url string) string {
	return schemeRegexp.ReplaceAllString(url, "")
}

func detectSoftwareWithTimeout(instance string, budget time.Duration) string {
	type result struct {
		software string
	}

	ch := make(chan result, 1)

	go func() {
		ch <- result{software: detectSoftware(instance)}
	}()

	select {
	case res := <-ch:
		return res.software
	case <-time.After(budget):
		return ""
	}
}

func detectSoftware(instance string) string {
	name := strings.ToLower(fetchNodeInfoSoftware(instance))

	if strings.Contains(name, "fchan") {
		return "fchan"
	}

	if name != "" {
		return "standard"
	}

	return ""
}

func fetchNodeInfoSoftware(instance string) string {
	doc, err := fetchJSON("https://" + instance + "/.well-known/nodeinfo")
	if err != nil {
		doc, err = fetchJSON("http://" + instance + "/.well-known/nodeinfo")
		if err != nil {
			return ""
		}
	}

	var discovery struct {
		Links []struct {
			Rel  string `json:"rel"`
			Href string `json:"href"`
		} `json:"links"`
	}

	if err := json.Unmarshal(doc, &discovery); err != nil {
		return ""
	}

	for _, link := range discovery.Links {
		if !strings.Contains(link.Rel, "nodeinfo") || link.Href == "" {
			continue
		}

		body, err := fetchJSON(link.Href)
		if err != nil {
			continue
		}

		var info struct {
			Software struct {
				Name string `json:"name"`
			} `json:"software"`
		}

		if err := json.Unmarshal(body, &info); err == nil && info.Software.Name != "" {
			return info.Software.Name
		}
	}

	return ""
}

func fetchJSON(url string) ([]byte, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, util.MakeError(err, "fetchJSON")
	}

	req.Header.Set("Accept", "application/json")

	resp, err := DoSignedAPGet(req)
	if err != nil {
		return nil, util.MakeError(err, "fetchJSON")
	}

	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return nil, util.MakeError(errors.New("unexpected status "+resp.Status), "fetchJSON")
	}

	body, err := readHardenedAPBody(resp)
	if err != nil {
		return nil, util.MakeError(err, "fetchJSON")
	}

	if err := verifyHardenedAPContentType(resp); err != nil {
		return nil, util.MakeError(err, "fetchJSON")
	}

	return body, nil
}
