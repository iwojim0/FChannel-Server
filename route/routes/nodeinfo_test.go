package routes

import (
	"testing"

	"github.com/FChannel0/FChannel-Server/config"
)

func TestNodeInfoDiscoveryLinksBothSchemas(t *testing.T) {
	originalDomain := config.Domain
	config.Domain = "http://example.test"
	defer func() { config.Domain = originalDomain }()

	doc := nodeInfoDiscoveryDocument()

	links, ok := doc["links"].([]map[string]string)
	if !ok || len(links) != 2 {
		t.Fatalf("nodeinfo discovery must expose two links: %+v", doc["links"])
	}

	for i, want := range []struct {
		rel  string
		href string
	}{
		{"http://nodeinfo.diaspora.software/ns/schema/2.0", "http://example.test/nodeinfo/2.0.json"},
		{"http://nodeinfo.diaspora.software/ns/schema/2.1", "http://example.test/nodeinfo/2.1.json"},
	} {
		if links[i]["rel"] != want.rel || links[i]["href"] != want.href {
			t.Fatalf("nodeinfo discovery link %d wrong: %+v", i, links[i])
		}
	}
}

func TestNodeInfoDocumentUsesNodeInfoShape(t *testing.T) {
	originalName := config.InstanceName
	originalSummary := config.InstanceSummary
	originalVersion := config.InstanceVersion
	defer func() {
		config.InstanceName = originalName
		config.InstanceSummary = originalSummary
		config.InstanceVersion = originalVersion
	}()

	config.InstanceName = "TestChan"
	config.InstanceSummary = "test"
	config.InstanceVersion = "1.2.3"

	doc := nodeInfoDocument("2.0", nodeInfoStats{
		LocalPosts:     10,
		RemotePosts:    4,
		ArchivedPosts:  2,
		AvgPostsPerDay: 1.5,
		LocalBoards:    3,
		ActiveMonth:    2,
		ActiveHalfyear: 3,
	})

	if doc["version"] != "2.0" {
		t.Fatalf("nodeinfo version lost: %+v", doc["version"])
	}

	for _, key := range []string{"nodeName", "nodeDescription"} {
		if _, exists := doc[key]; exists {
			t.Fatalf("nodeinfo must not leak nonstandard top-level %q: %+v", key, doc[key])
		}
	}

	software, ok := doc["software"].(map[string]interface{})
	if !ok || software["name"] != "fchan" || software["version"] != "1.2.3" {
		t.Fatalf("software block malformed: %+v", doc["software"])
	}

	protocols, ok := doc["protocols"].([]string)
	if !ok || len(protocols) != 1 || protocols[0] != "activitypub" {
		t.Fatalf("protocols must advertise activitypub: %+v", doc["protocols"])
	}

	if doc["openRegistrations"] != false {
		t.Fatalf("openRegistrations must be false: %+v", doc["openRegistrations"])
	}

	usage, ok := doc["usage"].(map[string]interface{})
	if !ok {
		t.Fatalf("usage missing: %+v", doc["usage"])
	}

	if usage["localPosts"] != 10 || usage["remotePosts"] != 4 {
		t.Fatalf("post counts missing: %+v", usage)
	}

	users, ok := usage["users"].(map[string]interface{})
	if !ok || users["total"] != 3 || users["activeMonth"] != 2 || users["activeHalfyear"] != 3 {
		t.Fatalf("user counts missing: %+v", usage["users"])
	}

	metadata, ok := doc["metadata"].(map[string]interface{})
	if !ok {
		t.Fatalf("metadata missing: %+v", doc["metadata"])
	}

	node, ok := metadata["node"].(map[string]interface{})
	if !ok || node["name"] != "TestChan" || node["description"] != "test" || node["version"] != "1.2.3" {
		t.Fatalf("node metadata missing: %+v", metadata["node"])
	}

	features, ok := metadata["features"].(map[string]bool)
	if !ok || !features["actor-update"] || !features["fep-67ff"] {
		t.Fatalf("feature advertisement missing: %+v", metadata["features"])
	}
}
