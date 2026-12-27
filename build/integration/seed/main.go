package main

import (
	"flag"
	"log"

	"github.com/FChannel0/FChannel-Server/activitypub"
	"github.com/FChannel0/FChannel-Server/config"
	"github.com/FChannel0/FChannel-Server/db"
)

func main() {
	board := flag.String("board", "", "board to create")
	captcha := flag.Bool("captcha", false, "require a captcha to post, like a production board")
	flag.Parse()

	if *board == "" {
		log.Fatal("missing -board")
	}

	if err := db.Connect(); err != nil {
		log.Fatal(err)
	}

	if existing, _ := activitypub.GetActorByNameFromDB(*board); existing.Id != "" {
		log.Println("board already exists:", existing.Id)
		return
	}

	id := config.Domain + "/" + *board

	actor := activitypub.Actor{
		Type:              "Service",
		Id:                id,
		Name:              *board,
		PreferredUsername: *board,
		Inbox:             id + "/inbox",
		Outbox:            id + "/outbox",
		Followers:         id + "/followers",
		Following:         id + "/following",
	}

	// The board answers a form post only after the captcha check passes, so a
	// board without that requirement cannot be posted to through the UI path.
	if *captcha {
		actor.AuthRequirement = append(actor.AuthRequirement, "captcha")
	}

	created, err := db.CreateNewBoard(actor)
	if err != nil {
		log.Fatal(err)
	}

	log.Println("created board:", created.Id)
}
