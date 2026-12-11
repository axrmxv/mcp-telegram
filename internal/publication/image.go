package publication

import (
	"bytes"
	"encoding/base64"
	"image"
	_ "image/jpeg"
	_ "image/png"
)

const MaxInlineImageBytes = 128 * 1024

// DecodeInlineImage bounds allocation and checks the file format and dimensions
// without decompressing a potentially large raster. No files or URLs are read.
func DecodeInlineImage(encoded string) ([]byte, string, error) {
	if len(encoded) > base64.StdEncoding.EncodedLen(MaxInlineImageBytes) {
		return nil, "", Code("image_too_large")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(data) == 0 {
		return nil, "", Code("invalid_image_base64")
	}
	if len(data) > MaxInlineImageBytes {
		return nil, "", Code("image_too_large")
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "jpeg" && format != "png") {
		return nil, "", Code("invalid_image_format")
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > 10000 || config.Height > 10000 || config.Width+config.Height > 10000 || config.Width > 20*config.Height || config.Height > 20*config.Width {
		return nil, "", Code("invalid_image_dimensions")
	}
	return data, "image/" + format, nil
}
