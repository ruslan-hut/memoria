package main

import (
	"context"
	"flag"
	"log"

	"github.com/ruslan/memoria/internal/app"
	"github.com/ruslan/memoria/internal/config"
)

func main() {
	configPath := flag.String("conf", "config/config.yaml", "path to config file")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}

	ctx := context.Background()

	application, err := app.New(ctx, cfg)
	if err != nil {
		log.Fatalf("init: %v", err)
	}

	if err := application.Run(ctx); err != nil {
		log.Fatalf("run: %v", err)
	}
}
