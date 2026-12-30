package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strconv"
	"strings"
	"time"
)

const (
	// How long a visitor has to type in the code they were shown.
	captchaLife   = 15 * time.Minute
	captchaDigits = 5
)

// captcha makes the "type the numbers you see" check on the sign-up form.
// It is not meant to defeat software that reads images; it only has to be a
// step that a bot wandering in from elsewhere does not know to take.
//
// Nothing is stored when a code is handed out: the token given with the
// picture is signed over the code, so the right answer can be recognised
// when it comes back.
type captcha struct {
	key []byte
}

func newCaptcha() captcha {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	return captcha{key}
}

// issue makes a new code, returning its token and a picture of it.
func (c captcha) issue(now time.Time) (token string, picture []byte, err error) {
	token, code, err := c.issueCode(now)
	if err != nil {
		return "", nil, err
	}
	picture, err = drawDigits(code)
	return token, picture, err
}

func (c captcha) issueCode(now time.Time) (token, code string, err error) {
	random := make([]byte, captchaDigits+8)
	if _, err := rand.Read(random); err != nil {
		return "", "", err
	}
	digits := make([]byte, captchaDigits)
	for i := range digits {
		digits[i] = '0' + random[i]%10
	}
	code = string(digits)
	id := hex.EncodeToString(random[captchaDigits:])
	expires := strconv.FormatInt(now.Add(captchaLife).Unix(), 10)

	// Signed twice: once so the token can be recognised as ours whatever is
	// typed, and once over the code so the right answer can be recognised.
	return strings.Join([]string{expires, id, c.sign(expires, id, ""), c.sign(expires, id, code)}, "."), code, nil
}

// check reports whether answer is the code that token was issued for. id
// names the code, so that the caller can refuse a second go at it; it is
// empty when the token is not one of ours or has expired.
func (c captcha) check(token, answer string, now time.Time) (id string, expires time.Time, ok bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 4 {
		return "", time.Time{}, false
	}
	unix, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || now.Unix() > unix {
		return "", time.Time{}, false
	}
	if !hmac.Equal([]byte(parts[2]), []byte(c.sign(parts[0], parts[1], ""))) {
		return "", time.Time{}, false
	}
	answer = strings.Join(strings.Fields(answer), "")
	ok = answer != "" && hmac.Equal([]byte(parts[3]), []byte(c.sign(parts[0], parts[1], answer)))
	return parts[1], time.Unix(unix, 0), ok
}

func (c captcha) sign(expires, id, code string) string {
	mac := hmac.New(sha256.New, c.key)
	fmt.Fprintf(mac, "%s.%s.%s", expires, id, code)
	return hex.EncodeToString(mac.Sum(nil))
}

// Each digit on a 5 by 7 grid.
var digitShapes = [10][7]string{
	{"01110", "10001", "10011", "10101", "11001", "10001", "01110"},
	{"00100", "01100", "00100", "00100", "00100", "00100", "01110"},
	{"01110", "10001", "00001", "00010", "00100", "01000", "11111"},
	{"11110", "00001", "00001", "01110", "00001", "00001", "11110"},
	{"00010", "00110", "01010", "10010", "11111", "00010", "00010"},
	{"11111", "10000", "11110", "00001", "00001", "10001", "01110"},
	{"00110", "01000", "10000", "11110", "10001", "10001", "01110"},
	{"11111", "00001", "00010", "00100", "01000", "01000", "01000"},
	{"01110", "10001", "10001", "01110", "10001", "10001", "01110"},
	{"01110", "10001", "10001", "01111", "00001", "00010", "01100"},
}

// drawDigits renders code as a PNG in the site's paper and ink colours.
func drawDigits(code string) ([]byte, error) {
	const (
		dot     = 6 // pixels per grid square
		gap     = 2 // grid squares between digits
		padding = 3 // grid squares around the edge
	)
	width := (2*padding + len(code)*5 + (len(code)-1)*gap) * dot
	height := (2*padding + 7) * dot
	img := image.NewPaletted(image.Rect(0, 0, width, height), color.Palette{
		color.RGBA{0xff, 0xfe, 0xfa, 0xff},
		color.RGBA{0x1b, 0x1d, 0x22, 0xff},
	})

	for i, digit := range code {
		if digit < '0' || digit > '9' {
			return nil, fmt.Errorf("captcha: %q is not a digit", digit)
		}
		left := (padding + i*(5+gap)) * dot
		for row, line := range digitShapes[digit-'0'] {
			for col, cell := range line {
				if cell != '1' {
					continue
				}
				for y := 0; y < dot; y++ {
					for x := 0; x < dot; x++ {
						img.SetColorIndex(left+col*dot+x, (padding+row)*dot+y, 1)
					}
				}
			}
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
