package dauth

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestLoopPacerBurstAndDelay(t *testing.T) {
	p := &loopPacer{
		burst:      2,
		window:     time.Second,
		delay:      30 * time.Millisecond,
		maxWaiting: 2,
	}
	mkReq := func(did string) *http.Request {
		r := httptest.NewRequest("POST", "https://dragons.hac.lp1.dragons.nintendo.net/v2/elicense_archives/publish", nil)
		r.Header.Set("User-Agent", "NintendoSDK Firmware/23.6.0-1.0 (platform:NX; did:"+did+"; eid:lp1)")
		return r
	}

	// First two requests for device A pass immediately.
	start := time.Now()
	for range 2 {
		if !p.pace(mkReq("aaaa1111")) {
			t.Fatal("burst request rejected")
		}
	}
	if time.Since(start) >= 20*time.Millisecond {
		t.Fatalf("burst requests were delayed: %v", time.Since(start))
	}

	// Third request for device A is paced by ~delay.
	start = time.Now()
	if !p.pace(mkReq("aaaa1111")) {
		t.Fatal("paced request rejected")
	}
	if time.Since(start) < 25*time.Millisecond {
		t.Fatalf("over-burst request was not paced: %v", time.Since(start))
	}

	// Independent device B still has its own fresh burst.
	start = time.Now()
	if !p.pace(mkReq("bbbb2222")) {
		t.Fatal("other device rejected")
	}
	if time.Since(start) >= 20*time.Millisecond {
		t.Fatalf("other device was delayed: %v", time.Since(start))
	}
}

func TestLoopPacerConcurrencyCap(t *testing.T) {
	p := &loopPacer{
		burst:      1,
		window:     time.Second,
		delay:      60 * time.Millisecond,
		maxWaiting: 1,
	}
	mkReq := func() *http.Request {
		r := httptest.NewRequest("POST", "https://dragons.hac.lp1.dragons.nintendo.net/v2/elicense_archives/publish", nil)
		r.Header.Set("User-Agent", "NintendoSDK Firmware/23.6.0-1.0 (platform:NX; did:cccc3333; eid:lp1)")
		return r
	}
	if !p.pace(mkReq()) {
		t.Fatal("initial burst failed")
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		p.pace(mkReq())
	}()
	time.Sleep(10 * time.Millisecond)
	if p.pace(mkReq()) {
		t.Fatal("expected concurrency cap to reject concurrent over-burst request")
	}
	wg.Wait()
}
