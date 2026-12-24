package data_session

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/switches"
)

// closeWait is the longest a call waits for its store to close. It bounds
// what a slow or dead database adds to an answer that is already there.
const closeWait = 500 * time.Millisecond

// closeStore releases the connections of a store from getStore. Only pgvector
// and Redis stores hold any: Pinecone's closes its index connection after each
// call, and the HTTP stores (Chroma, Qdrant, Weaviate) share netguard's
// transports, whose idle connections other calls reuse.
func closeStore(store any) {
	closeWithin(closeWait, func() { switches.CloseClient(store) })
}

// closeWithin runs closeFn and returns when it is done, or after wait. In
// that case closeFn goes on in the background: every client bounds its own
// close, so it ends.
func closeWithin(wait time.Duration, closeFn func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		closeFn()
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}
