//go:build !linux

package main

import "errors"

func ouvrirAppareil() (Appareil, error) {
	return nil, errors.New("ce programme se lance sur la liseuse")
}
