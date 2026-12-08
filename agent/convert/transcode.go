package convert

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // registers the GIF decoder
	_ "image/jpeg"
	"image/png"
	"slices"

	"github.com/urmzd/humagen-sdk/agent/types"
)

// transcodable are the image formats the standard library decodes.
var transcodable = []types.MediaType{types.MediaPNG, types.MediaJPEG, types.MediaGIF}

const (
	maxTranscodeInputBytes  = 32 << 20
	maxTranscodeOutputBytes = 32 << 20
	maxTranscodePixels      = 25_000_000
)

var errTranscodeLimit = errors.New("image transcode limit exceeded")

// transcode re-encodes an image the target does not take as PNG.
type transcode struct{}

// Transcode returns a convert converter that re-encodes a JPEG, PNG or GIF
// image as PNG for a target that takes PNG but not the image's own format,
// such as a GIF for a model that reads only JPEG and PNG. It keeps the
// first frame of an animated GIF.
func Transcode() types.Converter { return transcode{} }

func (transcode) Name() string                         { return "transcode" }
func (transcode) Version() string                      { return "2.png" }
func (transcode) Action() types.ModalityAction         { return types.ActConvert }
func (transcode) Produces(types.Part) []types.Modality { return []types.Modality{types.ModalityImage} }

func (transcode) Accepts(p types.Part) bool {
	src, ok := types.SourceOf(p)
	if !ok || len(src.Inline) == 0 {
		return false
	}
	_, img := p.(types.ImagePart)
	return img && slices.Contains(transcodable, baseType(src.MediaType))
}

// Fits implements types.TargetedConverter: the target must take PNG.
func (transcode) Fits(_ types.Part, target types.Offering) bool {
	_, ok := target.Modalities.Accepts(types.MediaPNG)
	return ok
}

func (transcode) Estimate(types.Part, types.Offering) (types.ConversionEstimate, error) {
	return types.ConversionEstimate{}, nil
}

func (transcode) Convert(ctx context.Context, p types.Part, _ types.ConvertEnv) ([]types.Part, types.ConversionUsage, error) {
	img := p.(types.ImagePart)
	if err := ctx.Err(); err != nil {
		return nil, types.ConversionUsage{}, err
	}
	if len(img.Source.Inline) > maxTranscodeInputBytes {
		return nil, types.ConversionUsage{}, fmt.Errorf("%w: input has %d bytes, limit %d", errTranscodeLimit, len(img.Source.Inline), maxTranscodeInputBytes)
	}

	config, _, err := image.DecodeConfig(bytes.NewReader(img.Source.Inline))
	if err != nil {
		return nil, types.ConversionUsage{}, fmt.Errorf("decode %s configuration: %w", img.Source.MediaType, err)
	}
	if err := validateImageDimensions(config.Width, config.Height); err != nil {
		return nil, types.ConversionUsage{}, err
	}
	if err := ctx.Err(); err != nil {
		return nil, types.ConversionUsage{}, err
	}

	decoded, _, err := image.Decode(bytes.NewReader(img.Source.Inline))
	if err != nil {
		return nil, types.ConversionUsage{}, fmt.Errorf("decode %s: %w", img.Source.MediaType, err)
	}
	bounds := decoded.Bounds()
	if err := validateImageDimensions(bounds.Dx(), bounds.Dy()); err != nil {
		return nil, types.ConversionUsage{}, err
	}
	if err := ctx.Err(); err != nil {
		return nil, types.ConversionUsage{}, err
	}

	b := &boundedImageBuffer{ctx: ctx, max: maxTranscodeOutputBytes}
	if err := png.Encode(b, decoded); err != nil {
		return nil, types.ConversionUsage{}, fmt.Errorf("encode png: %w", err)
	}
	src := types.Bytes(types.MediaPNG, b.Bytes())
	src.Filename = img.Source.Filename
	out := types.ImagePart{Source: src, ImageMeta: img.ImageMeta}
	out.Width, out.Height = bounds.Dx(), bounds.Dy()
	return []types.Part{out}, types.ConversionUsage{}, nil
}

func validateImageDimensions(width, height int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("%w: invalid dimensions %dx%d", errTranscodeLimit, width, height)
	}
	if width > maxTranscodePixels/height {
		return fmt.Errorf("%w: dimensions %dx%d exceed %d pixels", errTranscodeLimit, width, height, maxTranscodePixels)
	}
	return nil
}

type boundedImageBuffer struct {
	bytes.Buffer
	ctx context.Context
	max int
}

func (b *boundedImageBuffer) Write(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > b.max-b.Len() {
		return 0, fmt.Errorf("%w: encoded PNG exceeds %d bytes", errTranscodeLimit, b.max)
	}
	return b.Buffer.Write(p)
}
