package main

import (
	"fmt"
	"os"

	"github.com/kevindurb/focus-timer/internal/push"
)

// vapidgen prints a fresh VAPID key pair as environment assignments.
func main() {
	publicKey, privateKey, err := push.GenerateKeys()
	if err != nil {
		fmt.Fprintln(os.Stderr, "generate VAPID keys:", err)
		os.Exit(1)
	}
	fmt.Printf("VAPID_PUBLIC_KEY=%s\n", publicKey)
	fmt.Printf("VAPID_PRIVATE_KEY=%s\n", privateKey)
}
