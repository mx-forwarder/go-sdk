// Package mxforwarder is the Go SDK for MX Forwarder (https://mx-forwarder.com).
//
// Use test inboxes in end-to-end tests: trigger a flow that sends email, wait for
// it, read the OTP code or magic link, or assert that nothing was sent.
//
// Quick start:
//
//	mxf, err := mxforwarder.NewClient(mxforwarder.WithAPIKey(os.Getenv("MXF_API_KEY")))
//	if err != nil { log.Fatal(err) }
//	inbox, err := mxf.GetInbox(ctx, os.Getenv("MXF_INBOX_ID"))
//	if err != nil { log.Fatal(err) }
//
//	tag := mxforwarder.UniqueTag("signup")
//	to, err := inbox.Address(tag)   // "qa-7f3k2+signup-…@mx-inbox.dev"
//	if err != nil { log.Fatal(err) }
//	triggerSignup(to)                // your app sends the email
//	email, err := inbox.WaitForEmail(ctx, mxforwarder.Filters{To: to}, mxforwarder.WaitOptions{})
//	if err != nil { log.Fatal(err) }
//	code, err := mxforwarder.GetCode(email, nil)
//	if err != nil { log.Fatal(err) }
//	fmt.Println(code)
//
// See the Example* functions in this package for runnable, compiled examples.
package mxforwarder
