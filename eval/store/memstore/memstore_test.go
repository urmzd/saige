package memstore_test

import (
	"testing"

	"github.com/urmzd/humagen-sdk/eval/store"
	"github.com/urmzd/humagen-sdk/eval/store/memstore"
	"github.com/urmzd/humagen-sdk/eval/store/storetest"
)

func TestConformance(t *testing.T) {
	storetest.Run(t, func(*testing.T) store.Store { return memstore.New() })
}
