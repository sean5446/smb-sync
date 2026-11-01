package core

import (
	"net"
	"strconv"
)

func net_JoinHostPort(host string, port int) string {
	return net.JoinHostPort(host, strconv.Itoa(port))
}
