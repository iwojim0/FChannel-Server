package config

import (
	"bufio"
	"database/sql"
	"log"
	"os"
	"strconv"
	"strings"
)

var Port = ":" + GetConfigValue("instanceport", "3000")
var TP = GetConfigValue("instancetp", "")
var Domain = TP + "" + GetConfigValue("instance", "")
var InstanceName = GetConfigValue("instancename", "")
var InstanceSummary = GetConfigValue("instancesummary", "")
var InstanceVersion = func() string {
	if value := os.Getenv("FCHAN_VERSION"); value != "" {
		return value
	}

	return GetConfigValue("instanceversion", "0.1.1")
}()
var SiteEmail = GetConfigValue("emailaddress", "")      //contact@fchan.xyz
var SiteEmailUsername = GetConfigValue("emailuser", "") //contact@fchan.xyz
var SiteEmailPassword = GetConfigValue("emailpass", "")
var SiteEmailServer = GetConfigValue("emailserver", "") //mail.fchan.xyz
var SiteEmailPort = GetConfigValue("emailport", "")     //587
var SiteEmailNotifyTo = GetConfigValue("emailnotify", "")
var TorProxy = GetConfigValue("torproxy", "") //127.0.0.1:9050
var Salt = GetConfigValue("instancesalt", "")
var DBHost = GetConfigValue("dbhost", "localhost")
var DBPort, _ = strconv.Atoi(GetConfigValue("dbport", "5432"))
var DBUser = GetConfigValue("dbuser", "postgres")
var DBPassword = GetConfigValue("dbpass", "password")
var DBName = GetConfigValue("dbname", "server")
var CookieKey = GetConfigValue("cookiekey", "")
var ActivityStreams = "application/ld+json; profile=\"https://www.w3.org/ns/activitystreams\""
var AuthReq = []string{"captcha", "email", "passphrase"}
var PostCountPerPage = 10
var SupportedFiles = []string{"image/avif", "image/gif", "image/jpeg", "image/jxl", "image/png", "image/webp", "image/apng", "video/mp4", "video/ogg", "video/webm", "audio/mpeg", "audio/ogg", "audio/wav", "audio/wave", "audio/x-wav", "application/x-shockwave-flash"}
var Log = log.New(os.Stdout, "", log.Ltime)
var MediaHashs = make(map[string]string)
var Key = GetConfigValue("modkey", "")
var MinPostDelete = GetConfigValue("minpostdelete", "60")
var MaxPostDelete = GetConfigValue("maxpostdelete", "1800")

// ApStandard enables the standard ActivityPub wire format (Follow with
// object IRI, Accept with embedded Follow, attributedTo as actor IRI,
// FEP-1b12 Announce rebroadcast) for peers detected as non-FChannel
// software. Legacy federation with FChannel peers is unaffected.
var ApStandard = !strings.EqualFold(GetConfigValue("apstandardformat", ""), "false")

// ApDebug logs detailed ActivityPub inbox/verification diagnostics.
var ApDebug = strings.EqualFold(GetConfigValue("apdebug", ""), "true")

// APAllowPrivate permits outbound ActivityPub fetches to loopback, private and
// link-local addresses. Production deployments should leave this disabled;
// local integration oneboxes need it to federate with the test peer.
var APAllowPrivate = strings.EqualFold(GetConfigValue("apallowprivate", ""), "true") || strings.EqualFold(os.Getenv("AP_ALLOW_PRIVATE"), "true")

// APMaxFetchBytes caps the ActivityPub JSON document read from a remote HTTP
// response before the payload is parsed.
var APMaxFetchBytes = func() int64 {
	value := GetConfigValue("apmaxfetchsize", "2097152")
	if env := os.Getenv("AP_MAX_FETCH_SIZE"); env != "" {
		value = env
	}

	size, err := strconv.ParseInt(value, 10, 64)
	if err != nil || size <= 0 {
		return 2 << 20
	}

	return size
}()

// TODO: this is bad but I don't feel like doing a new config system yet, and I can't into computers
var MaxAttachmentSize, _ = strconv.Atoi(GetConfigValue("maxattachsize", "7340032"))
var MaxMindDB = GetConfigValue("maxminddb", "")
var TorExitList = GetConfigValue("torexitlist", "")
var ProxyHeader = GetConfigValue("proxyheader", "")
var Themes []string
var DB *sql.DB

// TODO Change this to some other config format like YAML
// to save into a struct and only read once
func GetConfigValue(value string, ifnone string) string {
	file, err := os.Open("config/config-init")

	if err != nil {
		Log.Println(err)
		return ifnone
	}

	defer file.Close()

	lines := bufio.NewScanner(file)

	for lines.Scan() {
		line := strings.SplitN(lines.Text(), ":", 2)
		if line[0] == value {
			return line[1]
		}
	}

	return ifnone
}
