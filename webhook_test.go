package mxforwarder_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// webhookTestSig computes the expected v2= webhook signature for test data.
func webhookTestSig(body []byte, deliveryID, timestamp, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(deliveryID + "." + timestamp + "."))
	mac.Write(body)
	return "v2=" + hex.EncodeToString(mac.Sum(nil))
}
