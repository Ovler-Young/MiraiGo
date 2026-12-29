package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Ovler-Young/MiraiGo/client/internal/network"
	"github.com/Ovler-Young/MiraiGo/utils"
)

// zoneLogin 记录一次登录之后 QQ 空间请求的情况
type zoneLogin struct {
	since    time.Time
	changed  bool         // 这次登录得到的 p_skey 与之前的不同
	renewAt  atomic.Int64 // QQ 要求更新 p_skey 的时间, 0 为没有给出
	requests atomic.Int64
	refused  atomic.Bool // 更新登录之后仍被拒绝, 下次登录之前不再请求
	accepted atomic.Bool // QQ 空间接受过这次登录

	afterRefusal bool // 因上次登录被拒绝而更新得到, 由 renewLock 保护
}

// ask 用这次登录请求一次, 并记下 QQ 空间是否接受
func (l *zoneLogin) ask(ctx context.Context, ask func(context.Context) (accepted bool, err error)) error {
	l.requests.Add(1)
	accepted, err := ask(ctx)
	if accepted && err == nil {
		l.accepted.Store(true)
	}
	return err
}

// zoneRefusal 为 QQ 空间不接受登录时给出的 code
type zoneRefusal int64

func (r zoneRefusal) Error() string {
	return fmt.Sprintf("refused with code %d", int64(r))
}

// hasZoneKey 返回是否有 QQ 空间的登录凭据, 到了 QQ 要求的时间时先更新登录
func (c *QQClient) hasZoneKey() bool {
	if _, ok := c.psKey("qzone.qq.com"); !ok {
		return false
	}
	login := c.zone.Load()
	if at := login.renewAt.Load(); at != 0 && time.Now().Unix() >= at {
		c.renewZoneLogin(login, nil)
	}
	return true
}

// renewZoneLogin 更新登录并返回现在的登录, old 已被别的请求更新过时不再更新.
// refusal 不为 nil 时 old 已被拒绝, 这时没有得到新的 p_skey 就不再请求, 连接断开时除外.
// old 本身因被拒绝而得到, 又从未被接受过时, 也不再更新和请求
func (c *QQClient) renewZoneLogin(old *zoneLogin, refusal error) *zoneLogin {
	c.renewLock.Lock()
	defer c.renewLock.Unlock()
	if c.zone.Load() != old || old.refused.Load() {
		return c.zone.Load()
	}
	if refusal != nil && old.afterRefusal && !old.accepted.Load() {
		c.stopZone(old, refusal)
		return old
	}
	if !c.Online.Load() || refusal == nil && old.renewAt.Swap(0) == 0 { // 到时间的更新只试一次
		return old
	}
	if refusal != nil {
		c.warning("%v, renewing the login", refusal)
	}
	drops := c.stat.DisconnectTimes.Load()
	_, err := c.renewLogin() // 错误已记入日志
	login := c.zone.Load()
	if login == old && (errors.Is(err, network.ErrConnectionClosed) || c.stat.DisconnectTimes.Load() != drops) {
		return old // 其间连接断开过, 即使已经重新连接, 也不表示 QQ 拒绝更新
	}
	if refusal != nil && login != old {
		login.afterRefusal = true
	}
	if refusal != nil && (login == old || !login.changed) && c.Online.Load() {
		login.refused.Store(true)
		c.warning("no other key for Zone, no more requests to it before the next login")
	}
	return login
}

// stopZone 在更新得到的 login 也被拒绝之后停止请求, 直到下次登录
func (c *QQClient) stopZone(login *zoneLogin, refusal error) {
	if !login.refused.Swap(true) {
		c.warning("%v with the renewed login too, no more requests to Zone before the next login", refusal)
	}
}

// ZoneRefused 返回 QQ 空间是否在更新登录之后仍拒绝这次登录. 这时只有重新登录才能继续请求
func (c *QQClient) ZoneRefused() bool {
	return c.zone.Load().refused.Load()
}

// askZone 用 ask 请求 QQ 空间, ask 在回答表明登录有效时返回 accepted. 登录被拒绝时更新登录, 同时被拒绝的请求只更新一次, 然后各自以新的时限再请求一次.
// 更新登录之后仍被拒绝时, 下次登录之前不再请求, 直接返回同样的拒绝. 因与 QQ 的连接断开而没有更新时返回普通的错误, 以后的请求再更新.
func (c *QQClient) askZone(ctx context.Context, name string, ask func(context.Context) (accepted bool, err error)) error {
	login := c.zone.Load()
	if login.refused.Load() {
		return fmt.Errorf("%s: %w", name, zoneRefusal(-3000))
	}
	err := login.ask(ctx, ask)
	var refusal zoneRefusal
	if !errors.As(err, &refusal) {
		return err
	}
	next := c.renewZoneLogin(login, err)
	if next.refused.Load() {
		return err
	}
	if next == login {
		return fmt.Errorf("%s: login not renewed, connection to QQ lost", name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err = next.ask(ctx, ask); errors.As(err, &refusal) {
		c.stopZone(next, err)
	}
	return err
}

// GetQzoneFeeds 读取一页 QQ 空间好友动态, attachInfo 为上一页返回的游标, 首页传空字符串.
// 返回接口的原始响应体, 登录被拒绝时也是. 请求 URL 含登录凭据, 因此所有错误都不携带 URL.
func (c *QQClient) GetQzoneFeeds(attachInfo string) ([]byte, error) {
	if !c.hasZoneKey() {
		return nil, errors.New("qzone: no qzone.qq.com login key")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	body := []byte(`{"code":-3000,"message":"Zone refused the login before, not asked again"}`)
	err := c.askZone(ctx, "qzone", func(ctx context.Context) (bool, error) {
		answer, err := c.getQzoneFeeds(ctx, attachInfo)
		if err != nil {
			return false, err
		}
		body = answer
		code := gjson.GetBytes(body, "code")
		if code.Int() == -3000 || strings.Contains(gjson.GetBytes(body, "message").String(), "登录") {
			return false, fmt.Errorf("qzone: %w", zoneRefusal(code.Int()))
		}
		return code.Exists() && code.Int() == 0, nil
	})
	var refusal zoneRefusal
	if err != nil && !errors.As(err, &refusal) {
		return nil, err
	}
	return body, nil
}

func (c *QQClient) getQzoneFeeds(ctx context.Context, attachInfo string) ([]byte, error) {
	query := url.Values{}
	query.Set("g_tk", fmt.Sprint(c.getGtk("qzone.qq.com")))
	query.Set("attach_info", attachInfo)
	query.Set("count", "10")
	query.Set("uin", fmt.Sprint(c.Uin))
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
