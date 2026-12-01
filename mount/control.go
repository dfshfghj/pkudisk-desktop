package mount

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"
)

type rcloneControl struct {
	addr, password string
}

func newRcloneControl() (*rcloneControl, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	defer listener.Close()
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, err
	}
	return &rcloneControl{addr: listener.Addr().String(), password: hex.EncodeToString(secret[:])}, nil
}

func (c *rcloneControl) stop() error {
	client := &http.Client{
		Transport: &http.Transport{},
		Timeout:   time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer client.CloseIdleConnections()
	// rclone starts its listener after the process starts. Closing the desktop
	// during that interval still gives the child time to accept the stop.
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodPost, "http://"+c.addr+"/core/quit", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.SetBasicAuth("bdwp", c.password)
		if res, err := client.Do(req); err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				return nil
			}
			return errors.New("rclone 拒绝卸载请求")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return errors.New("无法连接 rclone 的本地控制端点")
}
