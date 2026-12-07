//go:build !darwin || !cgo || magpie_cpu

package coreml

import "errors"

const Available = false

var errNone = errors.New("no CoreML here")

func Compile(pkg, out string) error { return errNone }

type Model struct {
	Device    string
	DeviceErr error
}

func Plan(path string) ([3]float64, error) { return [3]float64{}, errNone }

func Open(path string) (*Model, error) { return nil, errNone }

func (*Model) Run(x, mask []float32, s, h, k int) ([]float32, error) { return nil, errNone }
