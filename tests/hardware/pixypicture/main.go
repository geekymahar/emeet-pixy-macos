//go:build darwin

// pixypicture reads, and with "set" writes, the camera's picture controls.
// It is a hardware test tool: it uses the same bridge as the service and
// can reach only the five whitelisted controls.
//
//	pixypicture                 print every control
//	pixypicture set NAME VALUE  write one control (clamped to the device range)
//	pixypicture reset           write every control back to its factory default
package main

import (
	"fmt"
	"os"
	"strconv"

	"github.com/geekymahar/emeet-pixy-macos/internal/platform/darwin"
)

var controls = []struct {
	name string
	id   int
}{
	{"brightness", darwin.PicBrightness}, {"contrast", darwin.PicContrast}, {"saturation", darwin.PicSaturation},
	{"sharpness", darwin.PicSharpness}, {"backlight", darwin.PicBacklight},
}

func main() {
	var cam darwin.Camera
	args := os.Args[1:]
	switch {
	case len(args) == 3 && args[0] == "set":
		v, err := strconv.Atoi(args[2])
		if err != nil {
			fmt.Println("value must be a whole number")
			os.Exit(2)
		}
		for _, c := range controls {
			if c.name == args[1] {
				if err := cam.SetPicture(c.id, int32(v)); err != nil {
					fmt.Println("set failed:", err)
					os.Exit(1)
				}
			}
		}
	case len(args) == 1 && args[0] == "reset":
		for _, c := range controls {
			if r, err := cam.Picture(c.id); err == nil {
				_ = cam.SetPicture(c.id, r.Def)
			}
		}
	}
	for _, c := range controls {
		r, err := cam.Picture(c.id)
		if err != nil {
			fmt.Printf("%-11s %v\n", c.name, err)
			continue
		}
		fmt.Printf("%-11s cur %5d  min %5d  max %5d  default %5d\n", c.name, r.Cur, r.Min, r.Max, r.Def)
	}
}
