package viewer

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"sort"
	"strings"

	aiclient "softrains-detector-ai-client"
)

var (
	overlayBoxColor  = color.RGBA{R: 0, G: 255, B: 0, A: 255}   // bright green (matches softrains-detector viewer)
	overlayPoseColor = color.RGBA{R: 0, G: 200, B: 255, A: 255} // cyan for pose keypoints
	overlayTextBg    = color.RGBA{R: 0, G: 0, B: 0, A: 160}     // semi-transparent black label background
)

// poseKeyMap mirrors ../softrains-detector/pkg/imageprocessing/viewer.go.
var poseKeyMap = map[string]string{
	"nose":           "n",
	"left_eye":       "le",
	"right_eye":      "re",
	"left_ear":       "lar",
	"right_ear":      "rar",
	"left_shoulder":  "ls",
	"right_shoulder": "rs",
	"left_elbow":     "le",
	"right_elbow":    "re",
	"left_wrist":     "lw",
	"right_wrist":    "rw",
	"left_hip":       "lh",
	"right_hip":      "rh",
	"left_knee":      "lk",
	"right_knee":     "rk",
	"left_ankle":     "la",
	"right_ankle":    "ra",
}

// EncodeAnnotatedJPEG draws detection boxes, confidence labels, pose keypoints, and a top-left HUD
// banner onto a copy of src and encodes it as JPEG.
func EncodeAnnotatedJPEG(src image.Image, detections []aiclient.Detection, headerLine string, quality int) ([]byte, error) {
	if quality <= 0 || quality > 100 {
		quality = 90
	}
	annotated := RenderDetectionOverlay(src, detections, headerLine)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, annotated, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderDetectionOverlay returns a new *image.RGBA with bounding boxes, labels, pose keypoints,
// and an optional top-left status banner matching softrains-detector's viewer styling.
func RenderDetectionOverlay(src image.Image, detections []aiclient.Detection, headerLine string) *image.RGBA {
	sb := src.Bounds()
	w := sb.Dx()
	h := sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), src, sb.Min, draw.Src)

	// Scale stroke/font smoothly so overlays look crisp from 640x480 up to 4K (4096x1944).
	textScale := maxInt(1, minInt(4, w/800+1))
	if w <= 800 {
		textScale = 1
	}
	boxThickness := maxInt(2, textScale*2)
	poseRadius := maxInt(4, textScale*3)
	poseTextScale := maxInt(1, textScale-1)

	poseNames := make([]string, 0, len(poseKeyMap))
	for k := range poseKeyMap {
		poseNames = append(poseNames, k)
	}
	sort.Strings(poseNames)

	for _, det := range detections {
		rect := det.BoundingBox.Intersect(dst.Bounds())
		if rect.Empty() {
			continue
		}

		drawRectOutline(dst, rect, overlayBoxColor, boxThickness)

		label := fmt.Sprintf("human %.2f", det.Confidence)
		pad := 3 * textScale
		tw, th := measureText(label, textScale)
		lx := rect.Min.X
		ly := rect.Min.Y - th - pad*2 - 2
		if ly < 0 {
			ly = rect.Min.Y + boxThickness + 2
		}
		bgRect := image.Rect(lx, ly, lx+tw+pad*2, ly+th+pad*2)
		fillRectAlpha(dst, bgRect, overlayTextBg)
		drawText(dst, lx+pad, ly+pad, label, overlayBoxColor, textScale)

		boxW := det.BoundingBox.Dx()
		boxH := det.BoundingBox.Dy()
		for _, name := range poseNames {
			kp, ok := det.Pose[name]
			if !ok || kp.Confidence < 0.3 {
				continue
			}
			relX := clamp01(kp.X)
			relY := clamp01(kp.Y)
			px := clampInt(det.BoundingBox.Min.X+int(relX*float32(boxW)), 0, w-1)
			py := clampInt(det.BoundingBox.Min.Y+int(relY*float32(boxH)), 0, h-1)

			fillCircle(dst, px, py, poseRadius, overlayPoseColor)

			shortName := poseKeyMap[name]
			kpPad := 2 * poseTextScale
			ktw, kth := measureText(shortName, poseTextScale)
			klx := px + poseRadius + 2
			kly := py - kth - kpPad
			if kly < 0 {
				kly = py + 2
			}
			fillRectAlpha(dst, image.Rect(klx, kly, klx+ktw+kpPad*2, kly+kth+kpPad*2), overlayTextBg)
			drawText(dst, klx+kpPad, kly+kpPad, shortName, overlayPoseColor, poseTextScale)
		}
	}

	if headerLine != "" {
		pad := 4 * textScale
		tw, th := measureText(headerLine, textScale)
		margin := 8 * textScale
		bgRect := image.Rect(margin, margin, margin+tw+pad*2, margin+th+pad*2)
		fillRectAlpha(dst, bgRect, overlayTextBg)
		drawText(dst, margin+pad, margin+pad, headerLine, overlayBoxColor, textScale)
	}

	return dst
}

func drawRectOutline(img *image.RGBA, r image.Rectangle, c color.RGBA, thickness int) {
	if thickness < 1 {
		thickness = 1
	}
	b := img.Bounds()
	for t := 0; t < thickness; t++ {
		yTop := r.Min.Y + t
		yBot := r.Max.Y - 1 - t
		for x := r.Min.X; x < r.Max.X; x++ {
			if x >= b.Min.X && x < b.Max.X {
				if yTop >= b.Min.Y && yTop < b.Max.Y {
					img.SetRGBA(x, yTop, c)
				}
				if yBot >= b.Min.Y && yBot < b.Max.Y {
					img.SetRGBA(x, yBot, c)
				}
			}
		}
	}
	for t := 0; t < thickness; t++ {
		xLeft := r.Min.X + t
		xRight := r.Max.X - 1 - t
		for y := r.Min.Y; y < r.Max.Y; y++ {
			if y >= b.Min.Y && y < b.Max.Y {
				if xLeft >= b.Min.X && xLeft < b.Max.X {
					img.SetRGBA(xLeft, y, c)
				}
				if xRight >= b.Min.X && xRight < b.Max.X {
					img.SetRGBA(xRight, y, c)
				}
			}
		}
	}
}

func fillRectAlpha(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	clipped := r.Intersect(img.Bounds())
	if clipped.Empty() {
		return
	}
	alpha := uint32(c.A)
	invAlpha := 255 - alpha
	for y := clipped.Min.Y; y < clipped.Max.Y; y++ {
		row := (y - img.Rect.Min.Y) * img.Stride
		for x := clipped.Min.X; x < clipped.Max.X; x++ {
			off := row + (x-img.Rect.Min.X)*4
			img.Pix[off] = uint8((uint32(c.R)*alpha + uint32(img.Pix[off])*invAlpha) / 255)
			img.Pix[off+1] = uint8((uint32(c.G)*alpha + uint32(img.Pix[off+1])*invAlpha) / 255)
			img.Pix[off+2] = uint8((uint32(c.B)*alpha + uint32(img.Pix[off+2])*invAlpha) / 255)
			img.Pix[off+3] = 255
		}
	}
}

func fillCircle(img *image.RGBA, cx, cy, radius int, c color.RGBA) {
	b := img.Bounds()
	r2 := radius * radius
	for dy := -radius; dy <= radius; dy++ {
		y := cy + dy
		if y < b.Min.Y || y >= b.Max.Y {
			continue
		}
		for dx := -radius; dx <= radius; dx++ {
			if dx*dx+dy*dy > r2 {
				continue
			}
			x := cx + dx
			if x >= b.Min.X && x < b.Max.X {
				img.SetRGBA(x, y, c)
			}
		}
	}
}

const (
	glyphW = 5
	glyphH = 7
	glyphS = 1
)

func measureText(s string, scale int) (int, int) {
	if len(s) == 0 {
		return 0, 0
	}
	if scale < 1 {
		scale = 1
	}
	w := (len(s)*(glyphW+glyphS) - glyphS) * scale
	h := glyphH * scale
	return w, h
}

func drawText(img *image.RGBA, x, y int, s string, c color.RGBA, scale int) {
	if scale < 1 {
		scale = 1
	}
	b := img.Bounds()
	curX := x
	for _, ch := range strings.ToUpper(s) {
		glyph, ok := font5x7[ch]
		if !ok {
			glyph = font5x7[' ']
		}
		for row := 0; row < glyphH; row++ {
			bits := glyph[row]
			for col := 0; col < glyphW; col++ {
				if bits&(1<<(glyphW-1-col)) == 0 {
					continue
				}
				for sy := 0; sy < scale; sy++ {
					py := y + row*scale + sy
					if py < b.Min.Y || py >= b.Max.Y {
						continue
					}
					for sx := 0; sx < scale; sx++ {
						px := curX + col*scale + sx
						if px >= b.Min.X && px < b.Max.X {
							img.SetRGBA(px, py, c)
						}
					}
				}
			}
		}
		curX += (glyphW + glyphS) * scale
	}
}

func clamp01(v float32) float32 {
	return float32(math.Max(0, math.Min(1, float64(v))))
}

func clampInt(v, minV, maxV int) int {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

var font5x7 = map[rune][7]uint8{
	' ': {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00},
	'.': {0x00, 0x00, 0x00, 0x00, 0x00, 0x0C, 0x0C},
	':': {0x00, 0x0C, 0x0C, 0x00, 0x0C, 0x0C, 0x00},
	'-': {0x00, 0x00, 0x00, 0x1F, 0x00, 0x00, 0x00},
	'_': {0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x1F},
	'|': {0x04, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'/': {0x01, 0x02, 0x02, 0x04, 0x08, 0x08, 0x10},
	'(': {0x02, 0x04, 0x08, 0x08, 0x08, 0x04, 0x02},
	')': {0x08, 0x04, 0x02, 0x02, 0x02, 0x04, 0x08},
	'%': {0x19, 0x1A, 0x02, 0x04, 0x08, 0x0B, 0x13},
	'0': {0x0E, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0E},
	'1': {0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'2': {0x0E, 0x11, 0x01, 0x02, 0x04, 0x08, 0x1F},
	'3': {0x1F, 0x02, 0x04, 0x02, 0x01, 0x11, 0x0E},
	'4': {0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02},
	'5': {0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E},
	'6': {0x06, 0x08, 0x10, 0x1E, 0x11, 0x11, 0x0E},
	'7': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08},
	'8': {0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E},
	'9': {0x0E, 0x11, 0x11, 0x0F, 0x01, 0x02, 0x0C},
	'A': {0x0E, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'B': {0x1E, 0x11, 0x11, 0x1E, 0x11, 0x11, 0x1E},
	'C': {0x0E, 0x11, 0x10, 0x10, 0x10, 0x11, 0x0E},
	'D': {0x1C, 0x12, 0x11, 0x11, 0x11, 0x12, 0x1C},
	'E': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x1F},
	'F': {0x1F, 0x10, 0x10, 0x1E, 0x10, 0x10, 0x10},
	'G': {0x0E, 0x11, 0x10, 0x17, 0x11, 0x11, 0x0F},
	'H': {0x11, 0x11, 0x11, 0x1F, 0x11, 0x11, 0x11},
	'I': {0x0E, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0E},
	'J': {0x07, 0x02, 0x02, 0x02, 0x02, 0x12, 0x0C},
	'K': {0x11, 0x12, 0x14, 0x18, 0x14, 0x12, 0x11},
	'L': {0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1F},
	'M': {0x11, 0x1B, 0x15, 0x15, 0x11, 0x11, 0x11},
	'N': {0x11, 0x11, 0x19, 0x15, 0x13, 0x11, 0x11},
	'O': {0x0E, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'P': {0x1E, 0x11, 0x11, 0x1E, 0x10, 0x10, 0x10},
	'Q': {0x0E, 0x11, 0x11, 0x11, 0x15, 0x12, 0x0D},
	'R': {0x1E, 0x11, 0x11, 0x1E, 0x14, 0x12, 0x11},
	'S': {0x0F, 0x10, 0x10, 0x0E, 0x01, 0x01, 0x1E},
	'T': {0x1F, 0x04, 0x04, 0x04, 0x04, 0x04, 0x04},
	'U': {0x11, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0E},
	'V': {0x11, 0x11, 0x11, 0x11, 0x11, 0x0A, 0x04},
	'W': {0x11, 0x11, 0x11, 0x15, 0x15, 0x1B, 0x11},
	'X': {0x11, 0x11, 0x0A, 0x04, 0x0A, 0x11, 0x11},
	'Y': {0x11, 0x11, 0x11, 0x0A, 0x04, 0x04, 0x04},
	'Z': {0x1F, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1F},
}
