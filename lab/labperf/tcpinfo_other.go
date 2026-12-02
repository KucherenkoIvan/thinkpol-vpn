//go:build !linux

package main

import "net"

func totalRetrans(net.Conn) uint32 { return 0 }
