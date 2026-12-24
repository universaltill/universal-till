// The till of the browser tests for the support partner notice
// (run-till-partner-notice.sh): the real till, with the notice on. The shipped
// build has it compiled off (httpx.PartnerNoticeInBuild, ut-docs#8757).
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/universaltill/universal-till/internal/app"
	"github.com/universaltill/universal-till/internal/httpx"
)

func main() {
	httpx.SetPartnerNoticeForTest(true)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if err := app.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
