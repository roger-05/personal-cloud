//go:build !unix

package admin

import "errors"

func diskUsage(string) (uint64, uint64, error) {
	return 0, 0, errors.New("disk usage is not available on this platform")
}
