//go:build !linux

package main

import "errors"

func openDevice() (Device, error) {
	return nil, errors.New("this program runs on the e-reader")
}
