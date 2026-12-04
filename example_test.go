package mxforwarder_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"time"

	mxforwarder "github.com/mx-forwarder/go-sdk"
)

func Example() {
	ctx := context.Background()
	mxf, err := mxforwarder.NewClient() // reads MXF_API_KEY
	if err != nil {
		panic(err)
	}

	// Reuse a pre-created inbox across test runs.
	inbox, err := mxf.GetInbox(ctx, os.Getenv("MXF_INBOX_ID"))
	if err != nil {
		panic(err)
	}

	tag := mxforwarder.UniqueTag("signup")
	to, err := inbox.Address(tag) // "qa-7f3k2+signup-…@mx-inbox.dev"
	if err != nil {
		panic(err)
	}
	fmt.Println("send to:", to)

	// triggerSignup(to) — your app sends the email

	email, err := inbox.WaitForEmail(ctx,
		mxforwarder.Filters{To: to},
		mxforwarder.WaitOptions{Timeout: 60 * time.Second},
	)
	if err != nil {
		panic(err)
	}

	code, err := mxforwarder.GetCode(email, nil)
	if err != nil {
		panic(err)
	}
	fmt.Println("OTP:", code)
}

func ExampleGetLink() {
	var email mxforwarder.Email // ... received from WaitForEmail

	// First action link (verify / magic link / reset / invite).
	link, err := mxforwarder.GetLink(&email)
	if err != nil {
		panic(err)
	}
	fmt.Println(link)
}

func ExampleGetLink_urlContains() {
	var email mxforwarder.Email

	// URL must contain "/verify".
	link, err := mxforwarder.GetLink(&email, mxforwarder.LinkMatch{URL: "/verify"})
	if err != nil {
		panic(err)
	}
	fmt.Println(link)
}

func ExampleGetLink_actionFlag() {
	var email mxforwarder.Email

	// Look up a link by action flag without a helper.
	action := true
	link, err := mxforwarder.GetLink(&email, mxforwarder.LinkMatch{Action: &action})
	if err != nil {
		panic(err)
	}
	fmt.Println(link)
}

func ExampleGetCode_pattern() {
	var email mxforwarder.Email

	code, err := mxforwarder.GetCode(&email, regexp.MustCompile(`\d{6}`))
	if err != nil {
		panic(err)
	}
	fmt.Println(code)
}

func ExampleVerifyWebhook() {
	http.HandleFunc("/webhook", func(w http.ResponseWriter, r *http.Request) {
		// Limit body to 1 MiB and read it fully before verification.
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			http.Error(w, "request body too large or unreadable", http.StatusBadRequest)
			return
		}

		if err := mxforwarder.VerifyWebhook(body, r.Header, os.Getenv("WEBHOOK_SECRET")); err != nil {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}
