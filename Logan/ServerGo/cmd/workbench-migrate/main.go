package main

import (
	"flag"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"log"
	"logan/servergo/internal/workbench"
	"os"
)

func main() {
	direction := flag.String("direction", "", "records, snapshot or index")
	flag.Parse()
	dsn, namespace := os.Getenv("WORKBENCH_MYSQL_DSN"), os.Getenv("WORKBENCH_NAMESPACE")
	if dsn == "" || namespace == "" || (*direction != "records" && *direction != "snapshot" && *direction != "index") {
		log.Fatal("set WORKBENCH_MYSQL_DSN, WORKBENCH_NAMESPACE and -direction records|snapshot|index")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		log.Fatal("database unavailable")
	}
	store, err := workbench.NewMySQLStore(db, namespace)
	if err != nil {
		log.Fatal("cannot obtain namespace lease")
	}
	if *direction == "index" {
		err = store.ReindexEvents()
	} else {
		err = store.Convert(*direction == "snapshot")
	}
	store.Close()
	if err != nil {
		log.Fatal("conversion failed: ", err)
	}
	log.Print("verified and committed ", *direction)
}
