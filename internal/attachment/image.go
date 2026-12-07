package attachment

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"

	"shelton/internal/model"
)

// stripImageMetadata re-encodes JPEG/PNG images so EXIF/GPS/text chunks do not
// enter the attachment store. GIF is left untouched (it has no EXIF container
// in this pipeline).
func stripImageMetadata(data []byte, mimeType string) ([]byte, error) {
	switch mimeType {
	case "image/jpeg", "image/png":
	case "image/gif":
		return data, nil
	default:
		return nil, model.NewError(model.CodeInvalidInput, "attachment.image",
			fmt.Sprintf("image metadata stripping does not support %q", mimeType))
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "attachment.image", err)
	}
	var buffer bytes.Buffer
	switch format {
	case "jpeg":
		if err := jpeg.Encode(&buffer, img, &jpeg.Options{Quality: 90}); err != nil {
			return nil, model.WrapError(model.CodeInternal, "attachment.image", err)
		}
	case "png":
		if err := png.Encode(&buffer, img); err != nil {
			return nil, model.WrapError(model.CodeInternal, "attachment.image", err)
		}
	default:
		return nil, model.NewError(model.CodeInvalidInput, "attachment.image",
			fmt.Sprintf("image format %q is not supported", format))
	}
	return buffer.Bytes(), nil
}
