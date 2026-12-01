package disk

import (
	"context"
	"errors"
	"net/http"
)

// UserQuota reports the current account's personal storage in bytes.
type UserQuota struct {
	Used, Allocated int64
}

func (c *Client) UserQuota(ctx context.Context) (UserQuota, error) {
	var data struct {
		Used      *int64 `json:"used"`
		Allocated *int64 `json:"allocated"`
	}
	if err := c.json(ctx, http.MethodGet, efast+"quota/user", nil, &data); err != nil {
		return UserQuota{}, err
	}
	if data.Used == nil || data.Allocated == nil || *data.Used < 0 {
		return UserQuota{}, errors.New("网盘未返回可用的用量和配额")
	}
	return UserQuota{Used: *data.Used, Allocated: *data.Allocated}, nil
}
