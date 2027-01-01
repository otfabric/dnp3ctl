// SPDX-License-Identifier: MIT

//go:build !linux && !darwin

package leakcheck

// describeFD is not called where descriptors are not listed (openFDs).
func describeFD(int) string { return "" }
