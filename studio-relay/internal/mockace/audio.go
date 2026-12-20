package mockace

import (
	"bytes"
	"encoding/binary"
	"hash/fnv"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/http"
	"strconv"
)

// Audio constants (the real service: 48 kHz stereo).
const (
	SampleRate     = 48000
	MaxPCMFrames   = 1_536_000 // 32 seconds
	bytesPerPCM    = 8         // float32 x 2
	bytesPerWAV    = 4         // int16 x 2
	chunkFrames    = 8192
	wavHeaderBytes = 44
)

// Sample returns the mock audio at frame i. It is a fixed function of i, so a
// test can recompute any byte: left is a C major chord, right is C and G with B.
func Sample(i int64) (l, r float32) {
	t := float64(i) / SampleRate
	c := math.Sin(2 * math.Pi * 261.63 * t)
	e := math.Sin(2 * math.Pi * 329.63 * t)
	g := math.Sin(2 * math.Pi * 392.00 * t)
	b := math.Sin(2 * math.Pi * 493.88 * t)
	return float32((c + e + g) * 0.15), float32((c + g + b) * 0.15)
}

// writePCM streams frames [start, end) as float32 little-endian stereo.
func writePCM(w io.Writer, start, end int64) error {
	buf := make([]byte, chunkFrames*bytesPerPCM)
	for i := start; i < end; {
		n := int64(chunkFrames)
		if end-i < n {
			n = end - i
		}
		for k := int64(0); k < n; k++ {
			l, r := Sample(i + k)
			binary.LittleEndian.PutUint32(buf[k*8:], math.Float32bits(l))
			binary.LittleEndian.PutUint32(buf[k*8+4:], math.Float32bits(r))
		}
		if _, err := w.Write(buf[:n*bytesPerPCM]); err != nil {
			return err
		}
		i += n
	}
	return nil
}

func toInt16(f float32) int16 {
	v := float64(f) * 32767
	if v > 32767 {
		v = 32767
	} else if v < -32768 {
		v = -32768
	}
	return int16(math.Round(v))
}

// wavHeader is a canonical 44-byte header for 16-bit stereo PCM.
func wavHeader(frames int64) []byte {
	data := uint32(frames * bytesPerWAV)
	h := make([]byte, wavHeaderBytes)
	copy(h[0:], "RIFF")
	binary.LittleEndian.PutUint32(h[4:], 36+data)
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1) // PCM
	binary.LittleEndian.PutUint16(h[22:], 2) // channels
	binary.LittleEndian.PutUint32(h[24:], SampleRate)
	binary.LittleEndian.PutUint32(h[28:], SampleRate*bytesPerWAV)
	binary.LittleEndian.PutUint16(h[32:], bytesPerWAV)
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], data)
	return h
}

func writeWAV(w io.Writer, frames int64) error {
	if _, err := w.Write(wavHeader(frames)); err != nil {
		return err
	}
	buf := make([]byte, chunkFrames*bytesPerWAV)
	for i := int64(0); i < frames; {
		n := int64(chunkFrames)
		if frames-i < n {
			n = frames - i
		}
		for k := int64(0); k < n; k++ {
			l, r := Sample(i + k)
			binary.LittleEndian.PutUint16(buf[k*4:], uint16(toInt16(l)))
			binary.LittleEndian.PutUint16(buf[k*4+2:], uint16(toInt16(r)))
		}
		if _, err := w.Write(buf[:n*bytesPerWAV]); err != nil {
			return err
		}
		i += n
	}
	return nil
}

// Dummy MP3 (GET /mp3). It has the shape of the real file (an ID3v2 header,
// then MPEG-1 Layer III frames at 320 kbps, 48 kHz, stereo, as the real
// service's libsndfile export) but every frame body is zero: players may
// decode it as silence or reject it. Only the shape and the size matter.
const (
	mp3FrameBytes   = 960  // 144 * 320000 / 48000, no padding
	mp3FrameSamples = 1152 // samples per channel in one Layer III frame
)

// mp3ID3 is an empty ID3v2.4 tag header (size 0).
var mp3ID3 = []byte{'I', 'D', '3', 4, 0, 0, 0, 0, 0, 0}

// mp3FrameHeader: sync 0xFFF, MPEG-1, Layer III, no CRC; 320 kbps, 48 kHz,
// no padding; stereo.
var mp3FrameHeader = []byte{0xFF, 0xFB, 0xE4, 0x00}

// mp3Frames is the number of frames that hold `frames` samples per channel.
func mp3Frames(frames int64) int64 {
	return (frames + mp3FrameSamples - 1) / mp3FrameSamples
}

// mp3Bytes is the size of the dummy MP3 for `frames` samples per channel.
func mp3Bytes(frames int64) int64 {
	return int64(len(mp3ID3)) + mp3Frames(frames)*mp3FrameBytes
}

func writeMP3(w io.Writer, frames int64) error {
	if _, err := w.Write(mp3ID3); err != nil {
		return err
	}
	frame := make([]byte, mp3FrameBytes)
	copy(frame, mp3FrameHeader)
	for i, n := int64(0), mp3Frames(frames); i < n; i++ {
		if _, err := w.Write(frame); err != nil {
			return err
		}
	}
	return nil
}

// coverPNG draws a small deterministic 64x64 picture from the id.
func coverPNG(id string) []byte {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	sum := h.Sum32()
	base := color.RGBA{R: uint8(sum), G: uint8(sum >> 8), B: uint8(sum >> 16), A: 255}
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			c := base
			if (x/8+y/8)%2 == 0 {
				c = color.RGBA{R: 255 - base.R, G: 255 - base.G, B: 255 - base.B, A: 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

func contentLength(w http.ResponseWriter, n int64) {
	w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
}
