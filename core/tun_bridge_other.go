//go:build !linux && !android

package main

import "context"

// TunBridge is a no-op stub on Windows/macOS where kot manages OS TUN natively.
type TunBridge struct{}

func NewTunBridge(_ string, _ int, _ string, _ *LogBuffer) *TunBridge { return &TunBridge{} }
func (b *TunBridge) UpdateMixedListen(_ string)                       {}
func (b *TunBridge) Active() bool                                     { return false }
func (b *TunBridge) StartListener(_ context.Context) error            { return nil }
func (b *TunBridge) Detach()                                          {}
func (b *TunBridge) Close()                                           {}
