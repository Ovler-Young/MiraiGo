package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Ovler-Young/MiraiGo/utils"
)

// GroupAlbumItem 群相册一次上传中的一张图片或一个视频
type GroupAlbumItem struct {
	ID   string `json:"id"`
	Type string `json:"type"` // image 或 video
	URL  string `json:"url"`  // 可用的最大尺寸, QQ 未给出地址时为空
}

// GroupAlbumUpload 群相册的一次上传
type GroupAlbumUpload struct {
	Items []*GroupAlbumItem `json:"items"`
	Count int               `json:"count"` // QQ 给出的总项数, 大于 Items 的长度时其余各项未能确定
}

// groupAlbumQua 是请求中自称的 QQ 版本. 页面从 User-Agent 读取它, 读不到时按 6.2.0 处理
const groupAlbumQua = "V1_AND_SQ_8.9.50_3898_YYB_D"

// groupAlbumMaxLists 限制为补齐一次上传而请求相册列表的次数, 每次只给 10 张时也够 80 张
const groupAlbumMaxLists = 8

// groupAlbumPause 是同一次上传中相邻两项的上传时间最多相差的秒数. 在 5651 次真实的上传中, 只有 7 次有更长的停顿
const groupAlbumPause = 10

// GetGroupAlbumUpload 按相册顺序返回群相册卡片所指的一次上传的图片和视频.
// 卡片指向的页面最多列出前 9 项, 其余的从相册列表中补齐. 不能确定其余各项时只返回页面列出的项, 并记入日志.
func (c *QQClient) GetGroupAlbumUpload(groupCode int64, albumID, batchID string) (*GroupAlbumUpload, error) {
	if _, ok := c.sig.PsKeyMap["qzone.qq.com"]; !ok {
		return nil, errors.New("group album: no qzone.qq.com login key")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	upload := fmt.Sprintf("https://mobile.qzone.qq.com/photo/group/batch?i=%s&u=%d&p=%s&a=422&v=2&cmd=2",
		url.QueryEscape(albumID), groupCode, url.QueryEscape(batchID))
	page, err := c.getGroupAlbum(ctx, "/detail/"+url.QueryEscape(upload)+"/groupphoto?_wv=3&_proxy=1", false)
	if err != nil {
		return nil, err
	}
	album, err := parseGroupAlbumPage(page)
	if err != nil {
		return nil, err
	}
	pics := album.Get("picdata").Array()
	items, err := parseGroupAlbumItems(pics)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, errors.New("group album: no pictures in the answer")
	}
	count := int(album.Get("uploadnum").Int())
	if count <= len(items) {
		return &GroupAlbumUpload{items, len(items)}, nil
	}
	return &GroupAlbumUpload{append(items, c.restOfGroupAlbumUpload(ctx, groupCode, albumID, items, count-len(items))...), count}, nil
}

// restOfGroupAlbumUpload 从相册列表中取出与页面列出的 items 同一次上传的其余 missing 项. 不能确定时返回空, 不返回一部分
func (c *QQClient) restOfGroupAlbumUpload(ctx context.Context, groupCode int64, albumID string, items []*GroupAlbumItem, missing int) []*GroupAlbumItem {
	var (
		last, answer gjson.Result
		later, found []gjson.Result
		err          error
		lists        int
		complete     bool
	)
	lastID, listed := items[len(items)-1].ID, map[string]bool{}
	for _, item := range items {
		listed[item.ID] = true
	}
	for more := true; more && lists < groupAlbumMaxLists; lists++ {
		if answer, err = c.getGroupAlbumList(ctx, groupCode, albumID, lastID); err != nil {
			break
		}
		photos := answer.Get("data.photolist").Array()
		at := 0
		for at < len(photos) && photos[at].Get("lloc").String() != lastID {
			at++
		}
		before, photos := photos[:at], photos[at:]
		if len(photos) < 2 { // 不含 lastID, 或相册到此为止
			complete = len(photos) == 1 && len(found) == missing
			break
		}
		if lists == 0 {
			last = photos[0]
			for _, pic := range before { // 同一秒的图片在页面和列表中的顺序可能不同
				if pic.Get("uUploadTime").Int() == last.Get("uUploadTime").Int() && !listed[pic.Get("lloc").String()] {
					later = append(later, pic)
				}
			}
		}
		for _, pic := range photos[1:] {
			if !listed[pic.Get("lloc").String()] {
				later = append(later, pic)
			}
		}
		lastID = photos[len(photos)-1].Get("lloc").String()
		found, more = sameGroupAlbumUpload(last, later, missing)
		complete = !more && len(found) == missing
	}
	if complete {
		if items, err = parseGroupAlbumItems(found); err == nil {
			return items
		}
	}
	// 只记录字段名, 回答的内容含有地址和个人信息
	c.warning("group album: cannot tell the %d further items of an upload among %d in %d lists, error: %v, fields of the last list: %s",
		missing, len(later), lists, err, answer.Get("[@this.@keys,data.@keys,data.photolist.0.@keys]").Raw)
	return nil
}

// sameGroupAlbumUpload 从相册中排在 last 之后的 later 里选出与它同一次上传的 missing 项. 还需要看更后面的图片时 more 为 true, 无法确定时 found 不足 missing 项.
// 同一次上传的 clientkey 相同, 但有的客户端不填, 也不能确定同一个人的两次上传一定不同. 因此同一个人的下一张图片必须与取出的最后一项明显隔开:
// 两次上传混在一起时, 取满 missing 项后总会剩下几项, 紧跟在后面.
func sameGroupAlbumUpload(last gjson.Result, later []gjson.Result, missing int) (found []gjson.Result, more bool) {
	uploader, key, previous := last.Get("uploadUin").Int(), last.Get("clientkey").String(), last.Get("uUploadTime").Int()
	for _, pic := range later {
		uploaded := pic.Get("uUploadTime").Int()
		if uploaded == 0 {
			return nil, false
		}
		if previous-uploaded > groupAlbumPause && (key == "" || len(found) == missing) {
			return found, false
		}
		if pic.Get("uploadUin").Int() != uploader || pic.Get("clientkey").String() != key {
			continue
		}
		if len(found) == missing || uploaded > previous {
			return nil, false
		}
		found, previous = append(found, pic), uploaded
	}
	return found, true
}

// getGroupAlbumList 请求相册中 curID 前后的图片, 参数与页面的大图浏览器相同
func (c *QQClient) getGroupAlbumList(ctx context.Context, groupCode int64, albumID, curID string) (gjson.Result, error) {
	query := url.Values{}
	query.Set("cmd", "qunGetPhotoListEx")
	query.Set("qunid", fmt.Sprint(groupCode))
	query.Set("albumid", albumID)
	query.Set("curlloc", curID)
	query.Set("left", "1")
	query.Set("right", "1")
	query.Set("password", "")
	query.Set("get_comment", "0")
	query.Set("uin", fmt.Sprint(c.Uin))
	query.Set("g_tk", fmt.Sprint(c.getGtk("qzone.qq.com")))
	query.Set("qua", groupAlbumQua)
	query.Set("format", "json")
	query.Set("inCharset", "utf-8")
	query.Set("outCharset", "utf-8")
	body, err := c.getGroupAlbum(ctx, "?"+query.Encode(), true)
	if err != nil {
		return gjson.Result{}, err
	}
	if !gjson.ValidBytes(body) {
		return gjson.Result{}, errors.New("group album: malformed list")
	}
	return gjson.ParseBytes(body), groupAlbumRefusal(body)
}

// getGroupAlbum 读取群相册网页的一个地址. ajax 为 true 时 QQ 返回 JSON, 否则返回页面.
// 请求带有登录凭据, 因此不跟随重定向, 所有错误都不携带凭据与地址.
func (c *QQClient) getGroupAlbum(ctx context.Context, address string, ajax bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://h5.qzone.qq.com/groupphoto/inqq"+address, nil)
	if err != nil {
		return nil, errors.New("group album: build request failed")
	}
	req.Header.Set("Cookie", c.getCookiesWithDomain("qzone.qq.com"))
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 12) AppleWebKit/537.36 (KHTML, like Gecko) Version/4.0 Mobile Safari/537.36 "+groupAlbumQua+" QQ/8.9.50.10650 NetType/WIFI")
	if ajax {
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
	}
	client := http.Client{
		Transport:     utils.Client.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("group album: request failed: %w", errors.Unwrap(err)) // 外层的 *url.Error 含地址
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("group album: unexpected status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("group album: read response failed: %w", err)
	}
	return body, nil
}

// parseGroupAlbumPage 从页面内嵌的 window.syncData 中取出相册节点, 字段含义取自该页面的脚本
func parseGroupAlbumPage(page []byte) (gjson.Result, error) {
	_, script, ok := bytes.Cut(page, []byte("window.syncData = "))
	if !ok {
		return gjson.Result{}, errors.New("group album: page without data")
	}
	var data json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(script)).Decode(&data); err != nil {
		return gjson.Result{}, fmt.Errorf("group album: malformed data: %w", err)
	}
	return gjson.GetBytes(data, "detail_data.singledetail.5"), groupAlbumRefusal(data)
}

func groupAlbumRefusal(data []byte) error {
	for _, code := range gjson.GetManyBytes(data, "code", "ret") { // 页面在未登录时用 code, 其余情况用 ret
		if code.Int() != 0 {
			return fmt.Errorf("group album: refused with code %d", code.Int())
		}
	}
	return nil
}

func parseGroupAlbumItems(pics []gjson.Result) ([]*GroupAlbumItem, error) {
	var items []*GroupAlbumItem
	for _, pic := range pics {
		item := &GroupAlbumItem{ID: pic.Get("lloc").String(), Type: "image"}
		if item.ID == "" {
			return items, errors.New("group album: picture without id")
		}
		// 0 为原图, 1 为大图. 没有 origin_size 的原图不一定能加载
		sizes := []string{"photourl.1.url", "photourl.0.url", "photourl.11.url"}
		if pic.Get("origin_size").Int() > 0 {
			sizes = []string{"photourl.0.url", "photourl.1.url", "photourl.11.url"}
		}
		if pic.Get("videoflag").Int() == 1 {
			item.Type = "video"
			sizes = []string{"videodata.videourls.3.url", "videodata.videourl"} // 3 为原画
		}
		for _, size := range sizes {
			if item.URL = pic.Get(size).String(); item.URL != "" {
				break
			}
		}
		if strings.HasPrefix(item.URL, "//") {
			item.URL = "https:" + item.URL
		}
		items = append(items, item)
	}
	return items, nil
}
