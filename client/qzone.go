package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/Ovler-Young/MiraiGo/utils"
)

// GetQzoneFeeds 读取一页 QQ 空间好友动态, attachInfo 为上一页返回的游标, 首页传空字符串.
// 返回接口的原始响应体. 请求 URL 含登录凭据, 因此所有错误都不携带 URL.
func (c *QQClient) GetQzoneFeeds(attachInfo string) ([]byte, error) {
	if _, ok := c.sig.PsKeyMap["qzone.qq.com"]; !ok {
		return nil, errors.New("qzone: no qzone.qq.com login key")
	}
	query := url.Values{}
	query.Set("g_tk", fmt.Sprint(c.getGtk("qzone.qq.com")))
	query.Set("attach_info", attachInfo)
	query.Set("count", "10")
	query.Set("uin", fmt.Sprint(c.Uin))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://h5.qzone.qq.com/webapp/json/mqzone_feeds/getActiveFeeds?"+query.Encode(), nil)
	if err != nil {
		return nil, errors.New("qzone: build request failed")
	}
	req.Header.Set("User-Agent", utils.WebViewUserAgent)
	req.Header.Set("Cookie", c.getCookiesWithDomain("qzone.qq.com"))
	resp, err := utils.Client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("qzone: request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("qzone: unexpected status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("qzone: read response failed: %w", err)
	}
	return body, nil
}
