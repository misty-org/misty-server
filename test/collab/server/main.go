package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/misty-org/misty-server/internal/app"
	"github.com/misty-org/misty-server/internal/platform/config"
	"github.com/misty-org/misty-server/internal/platform/db"
	api "github.com/misty-org/misty-server/internal/platform/httpapi"
)

func main() {
	port := flag.String("port", "8090", "the port to listen on")
	self := flag.String("self", "", "this instance's own address")
	flag.Parse()
	if err := config.ApplyServerDefaults(); err != nil {
		log.Fatal(err)
	}
	database := &db.Database{}
	if err := database.Start(); err != nil {
		log.Fatal(err)
	}
	defer database.Stop()
	service, err := app.NewCollabServiceAt(database, api.NewMemoryLibraryObjectStore(), *self)
	if err != nil {
		log.Fatal(err)
	}
	defer service.Close()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	if err := service.Start(ctx); err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Addr: ":" + *port, Handler: service.Router, ReadHeaderTimeout: 10 * time.Second}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	serveErrors := make(chan error, 1)
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErrors <- err
			return
		}
		serveErrors <- nil
	}()
	log.Printf("Misty collab running on :%s", *port)
	select {
	case err := <-serveErrors:
		if err != nil {
			log.Fatal(err)
		}
		return
	case received := <-signals:
		log.Printf("received %s, handing rooms back", received)
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	service.Stop(shutdown)
	_ = server.Shutdown(shutdown)
	log.Println("Misty collab stopped")
}
