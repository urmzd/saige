package convert

import (
	"context"
	"errors"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/types"
)

func TestValidateImageDimensionsRejectsExpansion(t *testing.T) {
	if err := validateImageDimensions(1, 1); err != nil {
		t.Fatalf("ordinary dimensions: %v", err)
	}
	if err := validateImageDimensions(maxTranscodePixels, 2); !errors.Is(err, errTranscodeLimit) {
		t.Fatalf("oversized dimensions: %v, want errTranscodeLimit", err)
	}
	if err := validateImageDimensions(0, 1); !errors.Is(err, errTranscodeLimit) {
		t.Fatalf("zero dimensions: %v, want errTranscodeLimit", err)
	}
}

func TestBoundedImageBufferRejectsEncodedExpansion(t *testing.T) {
	b := &boundedImageBuffer{ctx: context.Background(), max: 4}
	if _, err := b.Write([]byte("1234")); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte("5")); !errors.Is(err, errTranscodeLimit) {
		t.Fatalf("err = %v, want errTranscodeLimit", err)
	}
	if b.String() != "1234" {
		t.Fatalf("buffer = %q, want bounded output", b.String())
	}
}

func TestTranscodeHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	part := types.Image(types.Bytes(types.MediaGIF, tinyGIF()))
	if _, _, err := (transcode{}).Convert(ctx, part, types.ConvertEnv{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
