// Package main demonstrates the response-cache provider decorator. Wrapping any
// types.Provider with cache.New memoizes Stream responses keyed by a
// deterministic hash of (model, messages, tools, schema). The first call streams
// live and is recorded; an identical second call replays the recorded deltas
// without touching the upstream provider, and reports UsageDelta{CacheHit: true}.
//
// The cache keys on the exact request, so a hit requires identical messages.
// This example calls the decorated provider directly with the same request twice
// to show the miss → hit transition cleanly.
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/urmzd/humagen-sdk/agent/cache/memcache"
	"github.com/urmzd/humagen-sdk/agent/provider/cache"
	"github.com/urmzd/humagen-sdk/agent/provider/ollama"
	"github.com/urmzd/humagen-sdk/agent/types"
)

func main() {
	base, err := ollama.New(ollama.Config{Host: "http://localhost:11434", Model: "llama3.2"})
	if err != nil {
		log.Fatal(err)
	}

	cached, err := cache.New(base, cache.Config{
		Cache:        memcache.New[cache.CachedResponse](),
		KeyNamespace: "demo",
	})
	if err != nil {
		log.Fatal(err)
	}

	request := []types.Message{
		types.SystemMsg(types.Text("You are concise.")),
		types.UserMsg(types.Text("Name three primary colors.")),
	}

	call := func(label string) {
		ch, err := cached.Stream(context.Background(), types.Request{Messages: types.ForModel(request)})
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s: ", label)
		for d := range ch {
			switch v := d.(type) {
			case types.PartDelta:
				fmt.Print(v.Text)
			case types.UsageDelta:
				if v.CacheHit {
					fmt.Print("  [served from cache]")
				}
			case types.ErrorDelta:
				log.Fatal(v.Error)
			}
		}
		fmt.Println()
	}

	call("first  (miss)")
	call("second (hit)")
}
