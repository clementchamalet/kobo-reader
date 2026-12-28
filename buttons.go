package main

import (
	"strconv"
	"strings"
	"time"
)

const (
	keyPower  = 116
	keyCover  = 59
	keyCover2 = 35
	longPress = 2 * time.Second
)

type inputEvent struct {
	typ, code uint16
	val       int32
}

// hasKey reads a "capabilities/key" mask of the kernel: 32-bit words in hexadecimal, highest first.
func hasKey(hidden string, code int) bool {
	m := strings.Fields(hidden)
	i := len(m) - 1 - code/32
	if i < 0 {
		return false
	}
	v, _ := strconv.ParseUint(m[i], 16, 32)
	return v>>(code%32)&1 == 1
}

// sortButtons: short press released, sleep or wakeup; two-second press, power off.
func sortButtons(emit func(hwKey)) func(inputEvent) {
	var long *time.Timer
	return func(e inputEvent) {
		if e.typ != 1 {
			return
		}
		switch e.code {
		case keyPower:
			switch e.val {
			case 1:
				if long != nil {
					long.Stop()
				}
				long = time.AfterFunc(longPress, func() { emit(powerOff) })
			case 0: // a release alone counts too: the press may have been lost during wakeup
				if long == nil || long.Stop() {
					emit(power)
				}
				long = nil
			}
		case keyCover, keyCover2:
			switch e.val {
			case 1:
				emit(coverClosed)
			case 0:
				emit(coverOpened)
			}
		}
	}
}
