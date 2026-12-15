package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"log"
	"os"
	"os/signal"

	"logan/servergo/internal/workbenchruntime"
)

func main() {
	expected := flag.String("expect", "", "source DatabaseSHA256 for restore comparison")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatal("unexpected arguments")
	}
	flag.Visit(func(f *flag.Flag) {
		if b, err := hex.DecodeString(*expected); err != nil || len(b) != 32 {
			log.Fatal("expected a SHA-256 digest")
		}
	})
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	report, err := workbenchruntime.VerifyRecovery(ctx)
	if encodeErr := json.NewEncoder(os.Stdout).Encode(report); encodeErr != nil {
		log.Fatal("report unavailable")
	}
	if err != nil {
		log.Fatal(err)
	}
	if *expected != "" && report.DatabaseSHA256 != *expected {
		log.Fatal("restore fingerprint mismatch")
	}
}
