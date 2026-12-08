// Command fakequobyte serves the in-memory fake Quobyte API (e2e fake mode).
package main

import (
	"log"
	"net/http"
	"os"

	"github.com/eigenmannmartin/quobyte-flashpin-operator/test/fakequobyte"
)

func main() {
	addr := ":7860"
	if v := os.Getenv("LISTEN_ADDR"); v != "" {
		addr = v
	}
	log.Printf("fake quobyte API listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, fakequobyte.New()))
}
