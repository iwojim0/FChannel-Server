# Usagi fork
This fork may break a number of features or introduce bugs which will rape your server, no support it provided.

# About

FChannel is a [libre](https://en.wikipedia.org/wiki/Free_and_open-source_software), [self-hostable](https://en.wikipedia.org/wiki/Self-hosting_(web_services)), [federated](https://en.wikipedia.org/wiki/Federation_(information_technology)), [imageboard](https://en.wikipedia.org/wiki/Imageboard) platform that utilizes [ActivityPub](https://activitypub.rocks/).

There are currently several instances federated with each other, for a full list see: https://fchan.xyz

There is an anon testing FChannel instances on TOR/Loki/I2P. Find more information here: https://fchan.xyz/g/MORL0KUT
It is a testing environment, so the instances might come and go.

## To Do List
Current things that will be implemented first are:
- A way to automatically index new instances into a list so others can discover instances as they come online.
- Setting up a server proxy so that clearnet instances can talk to TOR/Loki/I2P instances.
- Other improvements will be made over time, first it needs to be as easy as possible for new instances to come online and connect with others reliably.

Try and run your own instances and federate with one of the instances above.
Any contributions or suggestions are appreciated. Best way to give immediate feedback is the XMPP: `xmpp:general@rooms.fchannel.org` or Matrix: `#fchan:matrix.org`

## Development
To get started on hacking the code of FChannel, it is recommended you setup your
git hooks by simply running `git config core.hooksPath .githooks`.

This currently helps enforce the Go style guide, but may be expanded upon in the
future.

Before you make a pull request, ensure everything you changed works as expected,
and to fix errors reported by `go vet` and make your code better with
`staticcheck`.

## Server Installation and Configuration

### Minimum Server Requirements

- Go v1.19+
- PostgreSQL (pgcrypto extension required for user post deletion)
- ImageMagick
- exiv2

### Server Installation Instructions

- Ensure you have Golang installed and set a correct `GOPATH`
- `git clone` the software
- Copy `config-init` to `config/config-init` and change the values appropriately to reflect the instance.
- Create the database, username, and password for psql that is used in the `config` file.
- Build the server with `make`
- Start the server with `./fchan`.

### Server Configuration

#### config file

  `instance:fchan.xyz`  Domain name that the host can be located at without www and `http://` or `https://`

  `instancetp:https://` Transfer protocol your domain is using, should be https if possible. Do not put `https://` if you are using `http://`

  `instanceport:3000`   Port the server is running on locally, on your server.

  `instancename:FChan`  Full name that you want your instances to be called.

  `instancesummary:FChan is a federated image board instance.` Brief description of your instance.

  `instanceversion:0.1.1` Optional software version reported by NodeInfo. If omitted, defaults to
  `0.1.1`. Can also be set through `FCHAN_VERSION`.


  `dbhost:localhost`    Database host. Most likely leave as `localhost`.

  `dbport:5432`         Port number for database. Most likely leave the default value.

  `dbname:fchan_server` Database name for psql.

  `dbuser:admin`        Database user that can connect to dbname.

  `dbpass:password`     Database password for dbuser.


  `torproxy:127.0.0.1:9050`     Tor proxy route and port, leave blank if you do not want to support

  `instancesalt:put your salt string here`     Used for secure tripcodes currently.

  `modkey:3358bed397c1f32cf7532fa37a8778`     Set a static modkey instead of one randomly generated on restart.

  `apstandardformat:true`  Enable the standards-compliant ActivityPub wire format for peers detected as non-FChannel software (Mastodon, Mitra, etc.). Off by default; federation with FChannel peers keeps the legacy format. See [Standard ActivityPub federation](#standard-activitypub-federation-opt-in).

  `apdebug:true`  Log verbose ActivityPub inbox/signature/delivery diagnostics to the server log. Off by default.


  `emailserver:mail.fchan.xyz`

  `emailport:465`

  `emailaddress:contact@fchan.xyz`

  `emailpass:password`

  `emailnotify:email1@so.co, email2@bo.uo`     Comma seperated emails To.

### Standard ActivityPub federation (opt-in)

By default FChannel talks to other FChannel-Server instances using its legacy wire dialect,
which is unchanged and stays wire-compatible. With `apstandardformat:true`, outgoing
activities to peers detected as non-FChannel software (via nodeinfo `software.name`, cached
in the new `peer` table) are delivered in a standards-compliant shape:

- `Follow` carries the target as a plain `object` IRI (no embedded actor object).
- `Accept`/`Reject` embed the original `Follow` activity, including its `id`.
- Posts expose the board as `attributedTo`/`audience` (community semantics); the poster's
  free-text name is kept in a `postername` extension property.
- Rebroadcasts to standard-server followers go out as FEP-1b12 `Announce` of the note IRI
  instead of a redelivered `Create`.
- Outgoing `Create`/`Follow`/`Accept`/`Reject`/`Announce` activities carry an `id`.
- Answers addressed to remote actors carry AS2 `Mention` tags and visible mention markup.
- `>>IRI` quote links are exported as AS2 `Link` tags with `mediaType`
  `application/activity+json` and visible quote markup.
- Board profile changes emit signed `Update` activities whose `object` is the board actor
  document; incoming self-updates from remote actors refresh cached actor profiles.

Inbound processing is lenient about common JSON-LD shapes (IRI strings where objects are
expected, single values vs. arrays, object-form `attributedTo`, `icon`/`image`, etc.) and
processes `Accept`, `Reject`, `Announce`, `Update` and `Undo` activities in board and shared
inboxes — this works whether or not the flag is enabled.

### Federation documentation

FChannel-Server documents federation behavior in [`FEDERATION.md`](FEDERATION.md) and serves
that same file at `/.well-known/federation` and `/FEDERATION.md`. NodeInfo 2.0 and 2.1 expose
discovery links, software metadata, usage counts, and feature flags intended to match
[FEP-0151](https://codeberg.org/fediverse/fep/src/branch/main/fep/0151/fep-0151.md).

Related fixes shipped with this work:

- HTTP Signatures: a `Digest` header is sent on all deliveries and verified when present;
  `keyId` matching accepts fragment-suffixed actor URIs (`...#main-key`); unverifiable
  `Accept`/`Reject` responses are ignored instead of answered with a `Reject` (this used to
  create infinite reject storms between two servers).
- Actor documents publish `endpoints.sharedInbox`; the instance-wide `/inbox` endpoint is a
  real processor now; boards serve an FEP-1b12 `members` collection at `/:board/members`.
- `followers`/`following`/`outbox` are served as `OrderedCollection` documents with `id`.
- Deleted posts answer `410 Gone` with a `Tombstone` document.
- Webfinger replies use `application/jrd+json`, accept `application/activity+json` and
  `application/ld+json` self-links when resolving remote actors, and emit an exact
  `acct:board@instance` subject.
- NodeInfo no longer returns HTTP 500 on a freshly initialized database, uses
  `application/jrd+json` for discovery, publishes standard `usage.users` counts, and keeps
  nonstandard instance metadata under `metadata.node`.
- New database objects, applied automatically at startup: `follower.activityid` column and
  the `peer` table (peer software detection).

Known limitations: activity IRIs (`.../activity/...`) are generated but not served,
collection pagination (`first`/`next`) is not implemented, and delivery is still
best-effort with in-process retries rather than a durable queue.

### Federation test harness

`build/integration/` contains a self-contained two-instance test rig: `onebox-start.sh`
(spins up two servers + two databases in one container; set `APSTD_PEER=<host:port>` to
pre-seed A's peer detection as standard-format, see `onebox-std.sh`), `flow1.sh` (legacy
follow / auto-accept / post / remote-cache flow), `flow2.sh` (standard format: Follow-by-IRI,
Accept confirmation, Announce rebroadcast with remote fetch), `mitrarun.sh` (Mitra-style remote
actor with array `@context` follow; the `503` argument makes the fake's webfinger fail so only
AP-native actor-IRI resolution can complete the follow), `analyze3.sh` (state dump). The
`*-run.sh` wrappers invoke the in-container scripts from outside the builder; `build/env-start.sh`
creates the builder and `build/run-verify.sh` runs build + unit tests.

### Customization
Extra links to external boards, websites, etc... can be appended to the board navigation header by modifying [views/partials/extboards.html](views/partials/extboards.html).  
[Example with two external boards](views/partials/extboards.html.example) 

### Local testing

When testing on a local env when setting the `instance` value in the config file you have to append the port number to the local address eg. `instance:localhost:3000` with `instanceport` also being set to the same port.

If you want to test federation between servers locally you have to use your local ip as the `instance` eg. `instance:192.168.0.2:3000` and `instance:192.168.0.2:4000` adding the port to localhost will not route correctly.

### Managing the server

To access the managment page to create new boards or subscribe to other boards, when you start the server the console will output the `Mod key` and `Admin Login`
Use the `Mod key` by appending it to your server's url, `https://fchan.xyz/[Mod key]` once there you will be prompted for the `Admin Login` credentials.
You can manage each board by appending the `Mod key` to the desired board url: `https://fchan.xyz/[Mod Key]/g`
The `Mod key` is not static and is reset on server restart.

## Server Update

Check the git repo for the latest commits. If there are commits you want to update to, git pull and restart the instance.

## Networking

### NGINX Template

Use [Certbot](https://github.com/certbot/certbot), (or your tool of choice) to setup SSL.

```
server {
        listen 80;
        listen [::]:80;

        root /var/www/html;

        server_name DOMAIN_NAME;

        client_max_body_size 100M;

        location / {
                # First attempt to serve request as file, then
                # as directory, then fall back to displaying a 404.
                #try_files $uri $uri/ =404;
                proxy_pass http://localhost:3000;
                proxy_http_version 1.1;
                proxy_set_header Upgrade $http_upgrade;
                proxy_set_header Connection 'upgrade';
                proxy_set_header Host $host;
                proxy_set_header X-Real-IP $remote_addr;
                proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
                proxy_set_header X-Forwarded-Proto $scheme;
                proxy_cache_bypass $http_upgrade;
        }
}
```

#### Using Certbot With NGINX

- After installing Certbot and the Nginx plugin, generate the certificate: `sudo certbot --nginx --agree-tos --redirect --rsa-key-size 4096 --hsts --staple-ocsp --email YOUR_EMAIL -d DOMAIN_NAME`
- Add a job to cron so the certificate will be renewed automatically: `echo "0 0 * * *  root  certbot renew --quiet --no-self-upgrade --post-hook 'systemctl reload nginx'" | sudo tee -a /etc/cron.d/renew_certbot`

### Apache

`Please consider submitting a pull request if you set up a FChannel instance with Apache with instructions on how to do so`

### Caddy

`Please consider submitting a pull request if you set up a FChannel instance with Caddy with instructions on how to do so`

### Docker

A Dockerfile is provided, and an example `docker-compose.yml` exists to base your Docker setup on.
You should use the `config-init.docker` file to configure it and it will work more or less out of the box with it, you should just need some minor configuration changes to test it out.

Remember, you may need to look at [the section on local testing](#local-testing)
to use 100% of FChannel's features.
