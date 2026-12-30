package routes

import (
	"encoding/json"
	"strings"

	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/util"
	"github.com/gofiber/fiber/v2"
)

const (
	nodeInfoRepository = "https://github.com/FChannel0/FChannel-Server"
	nodeInfoHomepage   = "https://fchannel.org"
)

type nodeInfoStats struct {
	LocalPosts     int
	RemotePosts    int
	ArchivedPosts  int
	AvgPostsPerDay float64
	LocalBoards    int
	ActiveMonth    int
	ActiveHalfyear int
}

func nodeInfoDiscoveryDocument() map[string]interface{} {
	return map[string]interface{}{
		"links": []map[string]string{
			{
				"href": config.Domain + "/nodeinfo/2.0.json",
				"rel":  "http://nodeinfo.diaspora.software/ns/schema/2.0",
			},
			{
				"href": config.Domain + "/nodeinfo/2.1.json",
				"rel":  "http://nodeinfo.diaspora.software/ns/schema/2.1",
			},
		},
	}
}

func nodeInfoFeatures() map[string]bool {
	return map[string]bool{
		"webfinger":            true,
		"http-signatures":      true,
		"actor-update":         true,
		"legacy-fchannel-wire": true,
		"standard-wire-format": config.ApStandard,
		"fep-1b12":             true,
		"fep-0151":             true,
		"fep-67ff":             true,
		"fep-e232":             true,
	}
}

func nodeInfoDocument(version string, stats nodeInfoStats) map[string]interface{} {
	return map[string]interface{}{
		"version": version,
		"software": map[string]interface{}{
			"name":       "fchan",
			"version":    config.InstanceVersion,
			"repository": nodeInfoRepository,
			"homepage":   nodeInfoHomepage,
		},
		"protocols": []string{"activitypub"},
		"services": map[string]interface{}{
			"inbound":  []string{},
			"outbound": []string{},
		},
		"openRegistrations": false,
		"usage": map[string]interface{}{
			"users": map[string]interface{}{
				"total":          stats.LocalBoards,
				"activeMonth":    stats.ActiveMonth,
				"activeHalfyear": stats.ActiveHalfyear,
			},
			"localPosts":  stats.LocalPosts,
			"remotePosts": stats.RemotePosts,
		},
		"metadata": map[string]interface{}{
			"node": map[string]interface{}{
				"name":        config.InstanceName,
				"description": config.InstanceSummary,
				"software":    "FChannel",
				"version":     config.InstanceVersion,
				"features":    nodeInfoFeatures(),
			},
			"features":       nodeInfoFeatures(),
			"remotePosts":    stats.RemotePosts,
			"archivedPosts":  stats.ArchivedPosts,
			"avgPostsPerDay": stats.AvgPostsPerDay,
		},
	}
}

func fetchNodeInfoStats() (nodeInfoStats, error) {
	var stats nodeInfoStats

	query := `SELECT
	(SELECT COUNT(*) FROM activitystream WHERE type = 'Note') AS local,
	(SELECT COUNT(*) FROM cacheactivitystream WHERE type = 'Note') AS remote,
	(SELECT COUNT(*) FROM activitystream WHERE type = 'Archive') + (SELECT COUNT(*) FROM cacheactivitystream WHERE type = 'Archive') AS archived,
	COALESCE((SELECT AVG(last_4_week) AS avg_ppd FROM (
		SELECT COUNT(*) AS last_4_week
		FROM activitystream
		WHERE published::date > CURRENT_DATE - 28 AND type IN ('Note', 'Tombstone') AND mediatype = ''
		GROUP BY published::date
	) A), 0) AS avg_ppd,
	(SELECT COUNT(*) FROM actor WHERE name <> 'overboard') AS boards,
	(SELECT COUNT(DISTINCT actor) FROM activitystream WHERE type = 'Note' AND actor <> '' AND published::date > CURRENT_DATE - 30) AS active_month,
	(SELECT COUNT(DISTINCT actor) FROM activitystream WHERE type = 'Note' AND actor <> '' AND published::date > CURRENT_DATE - 180) AS active_halfyear`

	err := config.DB.QueryRow(query).Scan(
		&stats.LocalPosts,
		&stats.RemotePosts,
		&stats.ArchivedPosts,
		&stats.AvgPostsPerDay,
		&stats.LocalBoards,
		&stats.ActiveMonth,
		&stats.ActiveHalfyear,
	)

	return stats, util.MakeError(err, "fetchNodeInfoStats")
}

func NodeInfoDiscover(ctx *fiber.Ctx) error {
	ctx.Set("Content-Type", "application/jrd+json")

	links, err := json.Marshal(nodeInfoDiscoveryDocument())
	if err != nil {
		return util.MakeError(err, "NodeInfoDiscover")
	}

	return ctx.Send(links)
}

func NodeInfo(ctx *fiber.Ctx) error {
	schemaVersion := strings.TrimSuffix(ctx.Params("version"), ".json")

	if schemaVersion != "2.0" && schemaVersion != "2.1" {
		ctx.Status(fiber.StatusBadRequest)
		ctx.Set("Content-Type", "application/json")

		errorJSON, _ := json.Marshal(map[string]string{
			"error": "Nodeinfo schema version not handled",
		})

		return ctx.Send(errorJSON)
	}

	stats, err := fetchNodeInfoStats()
	if err != nil {
		return util.MakeError(err, "NodeInfo")
	}

	ctx.Set("Content-Type", "application/json")

	nodeinfo, err := json.Marshal(nodeInfoDocument(schemaVersion, stats))
	if err != nil {
		return util.MakeError(err, "NodeInfo")
	}

	return ctx.Send(nodeinfo)
}
