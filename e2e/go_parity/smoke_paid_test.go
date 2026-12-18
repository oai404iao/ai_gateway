//go:build paid_smoke

package e2e

import (
	"flag"
	"os"
	"testing"
)

var paidMode = flag.String("paid-smoke", "", "authorized paid upstream smoke mode")

func TestPaidUpstream(t *testing.T) {
	if *paidMode == "" || os.Getenv("RUN_REAL_UPSTREAM_SMOKE") != "1" {
		t.Skip("requires explicit paid smoke authorization")
	}
	cases, err := smokePlan(*paidMode, os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if !t.Run(c.operation+"/"+c.protocol, func(t *testing.T) { runSmoke(t, c) }) {
			break
		}
	}
}
