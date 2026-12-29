package client

import (
	"context"
	"crypto/md5"
	goBinary "encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Ovler-Young/MiraiGo/binary"
	"github.com/Ovler-Young/MiraiGo/binary/jce"
	"github.com/Ovler-Young/MiraiGo/client/internal/network"
	"github.com/Ovler-Young/MiraiGo/utils"
)

const (
	zoneAccepts  = `{"code":0,"message":"","data":{}}`
	zoneRefuses  = `{"code":-3000,"message":"请先登录"}`
	albumAccepts = `{"detail_data":{"singledetail":{"5":{"picdata":[{"lloc":"a"}]}}}}`
)

// qqStandIn plays QQ for a client that is online: it exchanges the keys of the login, takes registrations, answers
// other packets and serves the pages of Zone. Like QQ it reads a packet without D2 only under the key of the last registration.
type qqStandIn struct {
	c *QQClient

	mu       sync.Mutex
	conn     net.Conn          // the last one
	done     []string          // what has reached QQ, in order
	log      []string          // of the client
	keys     map[string][]byte // D2Key by D2
	session  []byte            // the key of the last registration
	accepted string            // the p_skey that Zone accepts

	exchange func(number int) (code byte, keys []byte) // the answer to a key exchange
	refuse   bool                                      // registrations
	zone     func(req *http.Request) string            // answers in place of Zone
}

func newQQStandIn(t *testing.T) *qqStandIn {
	s := newQQStandInBeforeTheStart(t)
	require.NoError(t, s.c.connect())
	require.NoError(t, s.c.registerClient())
	s.took()
	return s
}

// newQQStandInBeforeTheStart is for a client with a saved login that has not connected yet.
func newQQStandInBeforeTheStart(t *testing.T) *qqStandIn {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	webTransport, transport := utils.Client.Transport, http.DefaultTransport
	t.Cleanup(func() { utils.Client.Transport = webTransport })
	http.DefaultTransport = roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("no network") })
	c := NewClientEmpty() // asks QQ for its public key
	http.DefaultTransport = transport

	s := &qqStandIn{c: c, keys: map[string][]byte{"D2-0": testKey(0)}, session: testKey(0), accepted: "SECRET2"}
	s.exchange = func(number int) (byte, []byte) { return 0, loginKeys(number, "SECRET2") }
	utils.Client.Transport = roundTrip(s.serveZone)
	c.SetLogger(s)
	c.UseDevice(GenRandomDevice()) // sends a request
	s.took()
	c.Uin = 10000
	c.sig.D2, c.sig.D2Key, c.sig.TGT, c.sig.SKey = []byte("D2-0"), testKey(0), []byte("TGT-0"), []byte("SECRET0")
	c.sig.PsKeyMap = map[string][]byte{"qzone.qq.com": []byte("SECRET1")}
	c.oicq.WtSessionTicketKey = testKey(99)
	c.initServerOnce.Do(func() {})
	c.servers = []netip.AddrPort{netip.MustParseAddrPort(l.Addr().String())}
	c.LoginRenewedEvent.Subscribe(func(*QQClient, *LoginRenewedEvent) { s.add("saved") })
	go func() {
		exchanges := 0
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conn = conn
			s.mu.Unlock()
			s.serve(conn, &exchanges)
		}
	}()
	t.Cleanup(c.TCP.Close)
	t.Cleanup(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, line := range s.log {
			for _, private := range []string{"SECRET", "D2-", "TGT-", "g_tk", "https://", "滑条", "验证码", "扫码", "二维码", "设备锁", "限制登录", "登录失败", "快速重连失败", "登录过于频繁"} {
				assert.NotContains(t, line, private)
			}
		}
	})
	return s
}

func testKey(number int) []byte { return []byte(fmt.Sprintf("SECRET-KEY-%05d", number)) }

// loginKeys are the keys of a login with the p_skey for Zone, as QQ sends them. more are further fields or replace one of them,
// a nil value leaves the field out.
func loginKeys(number int, pskey string, more ...map[uint16][]byte) []byte {
	fields := map[uint16][]byte{
		0x10a: []byte(fmt.Sprintf("TGT-%d", number)),
		0x143: []byte(fmt.Sprintf("D2-%d", number)),
		0x305: testKey(number),
		0x120: []byte(fmt.Sprintf("SECRET-SKEY-%d", number)),
		0x512: binary.NewWriterF(func(w *binary.Writer) {
			w.WriteUInt16(1)
			w.WriteStringShort("qzone.qq.com")
			w.WriteStringShort(pskey)
			w.WriteStringShort("")
		}),
	}
	for _, m := range more {
		for tag, value := range m {
			fields[tag] = value
		}
	}
	return binary.NewWriterF(func(w *binary.Writer) {
		w.WriteUInt16(0)
		for tag, value := range fields {
			if value != nil {
				w.WriteUInt16(tag)
				w.WriteBytesShort(value)
			}
		}
	})
}

// exchangeAnswer is the payload of an answer to a key exchange, with the keys encrypted for a client that has d2Key.
func exchangeAnswer(code byte, keys, d2Key []byte) []byte {
	return binary.NewWriterF(func(w *binary.Writer) {
		w.WriteUInt16(11)
		w.WriteByte(code)
		w.WriteUInt16(0)
		w.WriteUInt16(0x119)
		key := md5.Sum(d2Key)
		w.WriteBytesShort(binary.NewTeaCipher(key[:]).Encrypt(keys))
	})
}

func wtloginPayload(answer []byte) []byte {
	return binary.NewWriterF(func(w *binary.Writer) {
		w.WriteByte(2)
		w.Write(make([]byte, 2+2+2+2+4+1))
		w.WriteByte(3)
		w.WriteByte(0)
		w.EncryptAndWrite(testKey(99), answer)
		w.WriteByte(3)
	})
}

func (s *qqStandIn) add(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = append(s.done, what)
}

// took returns what has reached QQ since the last call.
func (s *qqStandIn) took() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	done := s.done
	s.done = nil
	return done
}

func (s *qqStandIn) logged() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.log, "\n")
}

func (s *qqStandIn) Info(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, fmt.Sprintf(format, args...))
}
func (s *qqStandIn) Warning(format string, args ...any) { s.Info(format, args...) }
func (s *qqStandIn) Error(format string, args ...any)   { s.Info(format, args...) }
func (s *qqStandIn) Debug(format string, args ...any)   { s.Info(format, args...) }
func (s *qqStandIn) Dump([]byte, string, ...any)        {}

func (s *qqStandIn) serve(conn net.Conn, exchanges *int) {
	for {
		head := make([]byte, 4)
		if _, err := io.ReadFull(conn, head); err != nil {
			return
		}
		data := make([]byte, goBinary.BigEndian.Uint32(head)-4)
		if _, err := io.ReadFull(conn, data); err != nil {
			return
		}
		r := binary.NewReader(data)
		kind, encryption, key := network.RequestType(r.ReadInt32()), network.EncryptType(r.ReadByte()), make([]byte, 16)
		seq, d2 := int32(0), ""
		if kind == network.RequestTypeLogin {
			d2 = string(r.ReadInt32Bytes())
		} else {
			seq = r.ReadInt32()
		}
		s.mu.Lock()
		if encryption == network.EncryptTypeD2Key {
			if key = s.session; d2 != "" {
				key = s.keys[d2]
			}
		}
		s.mu.Unlock()
		r.ReadByte()
		_ = r.ReadString()
		r = binary.NewReader(binary.NewTeaCipher(key).Decrypt(r.ReadAvailable()))
		size := r.ReadInt32()
		if size < 4 || int(size) > r.Len()+4 {
			s.add("unreadable packet")
			continue
		}
		if kind == network.RequestTypeLogin {
			seq = r.ReadInt32()
			r.ReadBytes(4 + 4 + 12)
			r.ReadInt32Bytes()
		}
		command := r.ReadString()
		s.add(command)
		switch command {
		case "wtlogin.exchange_emp":
			*exchanges++
			code, keys := s.exchange(*exchanges)
			s.mu.Lock()
			s.keys[fmt.Sprintf("D2-%d", *exchanges)] = testKey(*exchanges)
			s.mu.Unlock()
			s.send(network.EncryptTypeEmptyKey, make([]byte, 16), seq, command, wtloginPayload(exchangeAnswer(code, keys, s.session)))
		case "wtlogin.login": // a success with the keys of D2-0
			answer := binary.NewWriterF(func(w *binary.Writer) {
				w.Write([]byte{0, 9, 0, 0, 0})
				w.WriteUInt16(0x119)
				w.WriteBytesShort(binary.NewTeaCipher(testKey(98)).Encrypt(loginKeys(0, "SECRET2")))
			})
			s.send(network.EncryptTypeEmptyKey, make([]byte, 16), seq, command, wtloginPayload(answer))
		case "StatSvc.register":
			answer := []byte{0x0A, 0xFC, 19, 0x0B} // a struct with only its last field, 0
			if s.refuse {
				answer = []byte{0x0A, 0x20, 1, 0xFC, 19, 0x0B} // and with a reply code
			}
			s.mu.Lock()
			s.session = key
			s.mu.Unlock()
			s.send(network.EncryptTypeD2Key, key, seq, command, (&jce.RequestPacket{
				SBuffer: (&jce.RequestDataVersion2{Map: map[string]map[string][]byte{
					"SvcRespRegister": {"QQService.SvcRespRegister": answer},
				}}).ToBytes(),
			}).ToBytes())
		default:
			s.send(network.EncryptTypeD2Key, key, seq, command, []byte("answer"))
		}
	}
}

func (s *qqStandIn) send(encryption network.EncryptType, key []byte, seq int32, command string, payload []byte) {
	frame := binary.NewWriterF(func(w *binary.Writer) {
		head := binary.NewWriterF(func(w *binary.Writer) {
			w.WriteUInt32(uint32(seq))
			w.WriteUInt32(0)
			w.WriteString("")
			w.WriteString(command)
			w.WriteString("")
			w.WriteUInt32(0)
		})
		w.WriteString(string(head))
		w.WriteString(string(payload))
	})
	packet := binary.NewWriterF(func(w *binary.Writer) {
		w.WriteUInt32(uint32(network.RequestTypeSimple))
		w.WriteByte(byte(encryption))
		w.WriteByte(0)
		w.WriteString("10000")
		w.EncryptAndWrite(key, frame)
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.conn.Write(binary.NewWriterF(func(w *binary.Writer) { w.WriteString(string(packet)) }))
}

// serveZone accepts a request with the right p_skey and the g_tk that belongs to it. The page has no g_tk.
func (s *qqStandIn) serveZone(req *http.Request) (*http.Response, error) {
	page := strings.HasPrefix(req.URL.Path, "/groupphoto/inqq/detail/")
	_, key, _ := strings.Cut(strings.TrimSuffix(req.Header.Get("Cookie"), ";"), "p_skey=")
	s.add("Zone " + key)
	s.mu.Lock()
	accepted := key == s.accepted && (page || req.URL.Query().Get("g_tk") == "515888317") // of SECRET2
	s.mu.Unlock()
	body := zoneRefuses
	switch {
	case s.zone != nil:
		body = s.zone(req)
	case accepted && page:
		body = albumAccepts
	case accepted:
		body = zoneAccepts
	}
	if page {
		return albumPage(body)(req)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// zoneAsks are the two kinds of requests to Zone. They return whether Zone answered, and fail the test unless it
// refused the login otherwise.
var zoneAsks = map[string]func(t *testing.T, c *QQClient) bool{
	"feed": func(t *testing.T, c *QQClient) bool {
		body, err := c.GetQzoneFeeds("")
		assert.NoError(t, err)
		if string(body) == zoneAccepts {
			return true
		}
		assert.Contains(t, string(body), `"code":-3000`)
		return false
	},
	"album": func(t *testing.T, c *QQClient) bool {
		upload, err := c.GetGroupAlbumUpload(123456, "V0album", "1")
		if err == nil {
			return assert.Len(t, upload.Items, 1)
		}
		assert.EqualError(t, err, "group album: refused with code -3000")
		return false
	},
}

func TestZoneRenewsTheLogin(t *testing.T) {
	renewed := []string{"Zone SECRET1", "wtlogin.exchange_emp", "saved", "StatSvc.register", "Zone SECRET2"}
	for name, test := range map[string]struct {
		accepted string // p_skey
		code     byte   // of the answer to the key exchange
		given    string // p_skey
		want     bool
		reached  []string
		log      string
	}{
		"accepted then":    {"SECRET2", 0, "SECRET2", true, renewed, "and 1 requests to Zone, key for Zone changed: yes"},
		"refused again":    {"another", 0, "SECRET2", false, renewed, "no more requests to Zone before the next login"},
		"same key":         {"SECRET2", 0, "SECRET1", false, renewed[:4], "and 1 requests to Zone, key for Zone changed: no"},
		"exchange refused": {"SECRET2", 1, "SECRET2", false, renewed[:2], "login not renewed: exchange_emp failed: 1"},
	} {
		for kind, ask := range zoneAsks {
			t.Run(name+"/"+kind, func(t *testing.T) {
				s := newQQStandIn(t)
				s.accepted = test.accepted
				s.exchange = func(number int) (byte, []byte) { return test.code, loginKeys(number, test.given) }
				assert.Equal(t, test.want, ask(t, s.c))
				assert.Equal(t, test.reached, s.took())
				assert.Contains(t, s.logged(), test.log)
				assert.True(t, s.c.Online.Load())

				for _, ask := range zoneAsks {
					assert.Equal(t, test.want, ask(t, s.c))
				}
				if test.want {
					assert.Equal(t, []string{"Zone SECRET2", "Zone SECRET2"}, s.took())
					return
				}
				assert.Empty(t, s.took(), "Zone and QQ must not be asked again")

				s.exchange = func(number int) (byte, []byte) { return 0, loginKeys(number, "SECRET2") }
				s.mu.Lock()
				s.accepted = "SECRET2"
				s.mu.Unlock()
				_, err := s.c.RenewLogin()
				require.NoError(t, err)
				assert.True(t, ask(t, s.c), "the next login is asked with again")
			})
		}
	}
}

// Without a connection to QQ there can be no new key, so the answer of Zone is not its last word and must not reach the caller.
func TestZoneRefusesTheLoginWithoutAConnection(t *testing.T) {
	answer := func(s *qqStandIn, code byte, then func()) {
		s.exchange = func(number int) (byte, []byte) {
			then()
			return code, loginKeys(number, "SECRET2")
		}
	}
	for name, test := range map[string]struct {
		lose    func(s *qqStandIn)
		reached []string
	}{
		"offline": {func(s *qqStandIn) { s.c.Online.Store(false) }, []string{"Zone SECRET1"}},
		"connection lost": {func(s *qqStandIn) {
			answer(s, 0, func() { s.c.Online.Store(false) })
		}, []string{"Zone SECRET1", "wtlogin.exchange_emp"}},
		"online again before the end": {func(s *qqStandIn) {
			answer(s, 1, func() { s.c.stat.DisconnectTimes.Add(1) })
		}, []string{"Zone SECRET1", "wtlogin.exchange_emp"}},
		"closed but still online": {func(s *qqStandIn) {
			s.c.TCP.PlannedDisconnect(nil) // these two tell the client, a moment later
			s.c.TCP.UnexpectedDisconnect(nil)
			s.c.TCP.Close()
		}, []string{"Zone SECRET1"}},
	} {
		for kind, prefix := range map[string]string{"feed": "qzone", "album": "group album"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				s := newQQStandIn(t)
				test.lose(s)
				var body []byte
				var err error
				if kind == "feed" {
					body, err = s.c.GetQzoneFeeds("")
				} else {
					_, err = s.c.GetGroupAlbumUpload(123456, "V0album", "1")
				}
				assert.EqualError(t, err, prefix+": login not renewed, connection to QQ lost")
				assert.Empty(t, body)
				assert.Equal(t, test.reached, s.took())

				if name == "closed but still online" {
					return // the reader of the closed connection could close a new one
				}
				s.c.Online.Store(true)
				answer(s, 0, func() {})
				assert.True(t, zoneAsks[kind](t, s.c))
				assert.Equal(t, []string{"Zone SECRET1", "wtlogin.exchange_emp", "saved", "StatSvc.register", "Zone SECRET2"}, s.took())
			})
		}
	}
}

// The request that is sent again can end without telling whether Zone accepts the renewed login.
func TestZoneRefusesTheRenewedLoginLater(t *testing.T) {
	for name, answer := range map[string]string{"other code": `{"code":-10001,"message":"busy"}`, "no code": `{}`, "not JSON": "busy"} {
		for kind, ask := range zoneAsks {
			t.Run(name+"/"+kind, func(t *testing.T) {
				s := newQQStandIn(t)
				asked := 0
				s.zone = func(*http.Request) string {
					if asked++; asked == 2 {
						return answer
					}
					return zoneRefuses
				}
				if kind == "feed" {
					_, _ = s.c.GetQzoneFeeds("")
				} else {
					_, _ = s.c.GetGroupAlbumUpload(123456, "V0album", "1")
				}
				assert.Equal(t, []string{"Zone SECRET1", "wtlogin.exchange_emp", "saved", "StatSvc.register", "Zone SECRET2"}, s.took())
				assert.False(t, ask(t, s.c))
				assert.Equal(t, []string{"Zone SECRET2"}, s.took(), "no other key exchange")
				assert.False(t, ask(t, s.c))
				assert.Empty(t, s.took(), "Zone and QQ must not be asked again")
			})
		}
	}
}

func TestZoneRefusesTheRenewedLoginToAnotherFirst(t *testing.T) {
	s := newQQStandIn(t)
	feed := make(chan bool, 2)
	s.c.LoginRenewedEvent.Subscribe(func(c *QQClient, _ *LoginRenewedEvent) {
		go func() { feed <- zoneAsks["feed"](t, c) }() // with the new key while the client registers
	})
	s.zone = func(req *http.Request) string {
		if strings.Contains(req.URL.Path, "groupphoto") && !strings.HasSuffix(req.Header.Get("Cookie"), "SECRET1;") {
			feed <- <-feed // the album is answered after the feed
		}
		return zoneRefuses
	}
	assert.False(t, zoneAsks["album"](t, s.c))
	assert.False(t, <-feed)
	assert.Equal(t, 1, strings.Count(strings.Join(s.took(), ","), "wtlogin.exchange_emp"))
	for _, ask := range zoneAsks {
		assert.False(t, ask(t, s.c))
	}
	assert.Empty(t, s.took(), "Zone and QQ must not be asked again")
}

func TestZoneRenewsTheLoginAgainAfterItWasAccepted(t *testing.T) {
	for kind, ask := range zoneAsks {
		t.Run(kind, func(t *testing.T) {
			s := newQQStandIn(t)
			s.exchange = func(number int) (byte, []byte) { return 0, loginKeys(number, fmt.Sprintf("SECRET%d", number+1)) }
			accepted := "SECRET2;"
			s.zone = func(req *http.Request) string {
				if !strings.HasSuffix(req.Header.Get("Cookie"), accepted) {
					return zoneRefuses
				}
				if strings.Contains(req.URL.Path, "groupphoto") {
					return albumAccepts
				}
				return zoneAccepts
			}
			assert.True(t, ask(t, s.c))
			s.took()
			accepted = "SECRET3;"
			assert.True(t, ask(t, s.c))
			assert.Equal(t, []string{"Zone SECRET2", "wtlogin.exchange_emp", "saved", "StatSvc.register", "Zone SECRET3"}, s.took())
		})
	}
}

func TestZoneRenewsTheLoginForAlbumList(t *testing.T) {
	s := newQQStandIn(t)
	pics := albumOf(strings.Repeat("a", 14))
	server := albumServer(pics, pics, 34, nil)
	s.zone = func(req *http.Request) string {
		if req.URL.Query().Get("g_tk") == "515888316" {
			return `{"ret":-3000}`
		}
		resp, _ := server(req)
		body, _ := io.ReadAll(resp.Body)
		data, _, _ := strings.Cut(strings.TrimPrefix(string(body), "<html><script>window.syncData = "), ";</script>")
		return data
	}
	upload, err := s.c.GetGroupAlbumUpload(123456, "V0album", "2147483669")
	require.NoError(t, err)
	assert.Len(t, upload.Items, 14)
	assert.Equal(t, []string{"Zone SECRET1", "Zone SECRET1", "wtlogin.exchange_emp", "saved", "StatSvc.register", "Zone SECRET2"}, s.took())
}

func TestZoneRenewsTheLoginOnceForAll(t *testing.T) {
	s := newQQStandIn(t)
	var together sync.WaitGroup
	together.Add(3)
	s.zone = func(req *http.Request) string {
		if strings.HasSuffix(req.Header.Get("Cookie"), "SECRET1;") {
			together.Done()
			together.Wait()
			return zoneRefuses
		}
		if strings.Contains(req.URL.Path, "groupphoto") {
			return albumAccepts
		}
		return zoneAccepts
	}
	var asked sync.WaitGroup
	for _, kind := range []string{"feed", "album", "feed"} {
		asked.Add(1)
		go func(ask func(*testing.T, *QQClient) bool) {
			defer asked.Done()
			assert.True(t, ask(t, s.c))
		}(zoneAsks[kind])
	}
	asked.Wait()
	reached := strings.Join(s.took(), ",")
	assert.Equal(t, 1, strings.Count(reached, "wtlogin.exchange_emp"))
	assert.Equal(t, 3, strings.Count(reached, "Zone SECRET1"))
	assert.Equal(t, 3, strings.Count(reached, "Zone SECRET2"))
}

func TestZoneKeepsTheLogin(t *testing.T) {
	s := newQQStandIn(t)
	for _, answer := range []string{`{"code":-10001,"message":"busy"}`, `{"code":0}`, `not JSON`} {
		s.zone = func(*http.Request) string { return answer }
		body, err := s.c.GetQzoneFeeds("")
		assert.NoError(t, err)
		assert.Equal(t, answer, string(body))
	}
	for _, code := range []string{"-12102", "-12108", "-12124"} {
		s.zone = func(*http.Request) string { return `{"ret":` + code + `}` }
		_, err := s.c.GetGroupAlbumUpload(123456, "V0album", "1")
		assert.EqualError(t, err, "group album: refused with code "+code)
	}
	assert.Equal(t, strings.Split(strings.Repeat("Zone SECRET1,", 5)+"Zone SECRET1", ","), s.took())
}

func TestRenewLoginKeepsTheLoginAfterABrokenAnswer(t *testing.T) {
	whole := loginKeys(1, "SECRET2")
	for name, keys := range map[string][]byte{
		"no D2":        loginKeys(1, "SECRET2", map[uint16][]byte{0x143: nil}),
		"no D2Key":     loginKeys(1, "SECRET2", map[uint16][]byte{0x305: nil}),
		"no TGT":       loginKeys(1, "SECRET2", map[uint16][]byte{0x10a: nil}),
		"short D2Key":  loginKeys(1, "SECRET2", map[uint16][]byte{0x305: []byte("short")}),
		"cut off":      whole[:len(whole)-3],
		"nothing":      nil,
		"other format": []byte(strings.Repeat("text", 20)),
	} {
		t.Run(name, func(t *testing.T) {
			s := newQQStandIn(t)
			s.exchange = func(int) (byte, []byte) { return 0, keys }
			token := s.c.GenToken()
			_, err := s.c.RenewLogin()
			assert.Error(t, err)
			assert.Equal(t, token, s.c.GenToken())
			assert.Equal(t, "SECRET0", s.c.getSKey())
			assert.True(t, s.c.Online.Load())
			assert.Equal(t, []string{"wtlogin.exchange_emp"}, s.took())
		})
	}
}

func TestRenewLoginOnlyWhenAsked(t *testing.T) {
	s := newQQStandIn(t)
	changed, err := s.c.RenewLogin()
	require.NoError(t, err)
	assert.True(t, changed)
	token := s.c.GenToken()
	assert.Contains(t, string(token), "D2-1")
	for name, d2Key := range map[string][]byte{"doubled": testKey(0), "late": testKey(1)} {
		_, _ = decodeExchangeEmpResponse(s.c, &network.Packet{Payload: exchangeAnswer(0, loginKeys(2, "SECRET3"), d2Key)})
		assert.Equal(t, token, s.c.GenToken(), name)
		assert.Contains(t, s.c.getCookiesWithDomain("qzone.qq.com"), "SECRET2", name)
	}

	s.c.Online.Store(false)
	s.took()
	_, err = s.c.RenewLogin()
	assert.EqualError(t, err, "not online")
	assert.Empty(t, s.took())
}

func TestRefusedRegistrationOnline(t *testing.T) {
	s := newQQStandIn(t)
	s.refuse = true
	changed, err := s.c.RenewLogin()
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Contains(t, s.logged(), "register with the renewed login failed: reg failed")
	assert.True(t, s.c.Online.Load())
}

func TestRefusedRegistrationAtTheStart(t *testing.T) {
	s := newQQStandInBeforeTheStart(t)
	s.refuse = true
	assert.ErrorContains(t, s.c.TokenLogin(s.c.GenToken()), "register error: reg failed")
	assert.Equal(t, []string{"wtlogin.exchange_emp", "StatSvc.register"}, s.took())
	assert.Contains(t, string(s.c.GenToken()), "D2-1")
	assert.False(t, s.c.Online.Load())
}

func TestRenewLoginWithoutKeysForPages(t *testing.T) {
	for name, keys := range map[string][]byte{"left out": nil, "empty": {0, 0}} {
		t.Run(name, func(t *testing.T) {
			s := newQQStandIn(t)
			s.exchange = func(number int) (byte, []byte) {
				return 0, loginKeys(number, "", map[uint16][]byte{0x120: nil, 0x512: keys})
			}
			changed, err := s.c.RenewLogin()
			require.NoError(t, err)
			assert.False(t, changed)
			assert.Contains(t, string(s.c.GenToken()), "D2-1")
			assert.Equal(t, "uin=o10000; skey=SECRET0; p_uin=o10000; p_skey=SECRET1;", s.c.getCookiesWithDomain("qzone.qq.com"))
		})
	}
}

func TestPacketsWhileTheLoginIsRenewed(t *testing.T) {
	s := newQQStandIn(t)
	early, late := make(chan error, 1), make(chan error, 1)
	send := func(command string, result chan error) {
		answer, err := s.c.SendSsoPacket(command, nil)
		if err == nil && string(answer) != "answer" {
			err = fmt.Errorf("answered with %q", answer)
		}
		result <- err
	}
	// The answer to a packet from before the renewal comes under the old key, after the client has taken the new one.
	var seq int32
	s.c.LoginRenewedEvent.Subscribe(func(c *QQClient, _ *LoginRenewedEvent) {
		handled := make(chan struct{})
		c.handlers.Store(uint16(seq), &handlerInfo{fun: func(answer any, _ error) {
			assert.Equal(t, "old", string(answer.([]byte)))
			close(handled)
		}, dynamic: true})
		s.send(network.EncryptTypeD2Key, testKey(0), seq, "Test.Before", []byte("old"))
		select {
		case <-handled:
			early <- nil
		case <-time.After(5 * time.Second):
			early <- errors.New("not read")
		}
		// QQ could not read this one before the registration.
		go send("Test.During", late)
		time.Sleep(50 * time.Millisecond)
	})
	seq = 7
	_, err := s.c.RenewLogin()
	require.NoError(t, err)
	assert.NoError(t, <-early)
	assert.NoError(t, <-late)
	assert.True(t, s.c.Online.Load())
	assert.Equal(t, []string{"wtlogin.exchange_emp", "saved", "StatSvc.register", "Test.During"}, s.took())
}

func TestZoneKeyIsRenewedWhenQQWantsIt(t *testing.T) {
	entries := func(rest string) []byte { // D2 after 30 days, the p_skey after an hour
		return []byte("\x00\x00\x00\x02" + "\x01\x43\x00\x27\x8d\x00" + rest + "\x05\x12\x00\x00\x0e\x10" + rest)
	}
	want := map[string]uint32{"0x143": 2592000, "0x512": 3600}
	assert.Equal(t, want, readT138(entries("")))
	assert.Equal(t, want, readT138(entries("\x00\x00\x00\x00")))
	for _, data := range []string{"", "\x00\x00", "\x00\x00\x00\x00", "\x00\x00\x00\x01\x05\x12", "\x00\x00\x00\x02\x05\x12\x00\x00\x0e\x10\x01"} {
		assert.Empty(t, readT138([]byte(data)))
	}

	s := newQQStandIn(t)
	s.exchange = func(number int) (byte, []byte) {
		if number == 1 {
			return 0, loginKeys(number, "SECRET2", map[uint16][]byte{0x138: entries("")})
		}
		return 1, nil
	}
	_, err := s.c.RenewLogin()
	require.NoError(t, err)
	assert.Contains(t, s.logged(), "map[0x143:2592000 0x512:3600]")
	at := &s.c.zone.Load().renewAt
	assert.InDelta(t, time.Now().Unix()+3600, at.Load(), 5)
	s.took()
	assert.True(t, zoneAsks["feed"](t, s.c))
	assert.Equal(t, []string{"Zone SECRET2"}, s.took())

	at.Store(time.Now().Unix() - 1)
	s.c.Online.Store(false) // for a moment, then with the same login
	assert.True(t, zoneAsks["album"](t, s.c))
	assert.Equal(t, []string{"Zone SECRET2"}, s.took())
	s.c.Online.Store(true)
	for i := 0; i < 2; i++ { // with the present key when QQ gives no other, and without another try
		assert.True(t, zoneAsks["album"](t, s.c))
	}
	assert.Equal(t, []string{"wtlogin.exchange_emp", "Zone SECRET2", "Zone SECRET2"}, s.took())
}

func TestZoneAsksAgainWithAFreshTimeLimit(t *testing.T) {
	s := newQQStandIn(t)
	ctx, cancel := context.WithCancel(context.Background())
	asked := 0
	err := s.c.askZone(ctx, "test", func(ctx context.Context) (bool, error) {
		if asked++; asked == 1 {
			cancel()
			return false, zoneRefusal(-3000)
		}
		return true, ctx.Err()
	})
	assert.NoError(t, err)
	assert.Equal(t, 2, asked)
}

func TestLoginForTheTokenOnly(t *testing.T) {
	s := newQQStandInBeforeTheStart(t)
	s.c.TokenOnly = true
	s.c.Device().TgtgtKey = testKey(98)
	require.NoError(t, s.c.connect())
	res, err := s.c.QRCodeLogin(&QRCodeLoginInfo{})
	require.NoError(t, err)
	require.True(t, res.Success)
	assert.Contains(t, string(s.c.GenToken()), "D2-0")

	s.mu.Lock()
	_ = s.conn.Close() // while the user still has to answer something
	s.mu.Unlock()
	require.Eventually(t, func() bool { _, err := s.c.QRCodeLogin(&QRCodeLoginInfo{}); return err == nil }, 5*time.Second, 50*time.Millisecond)
	for _, command := range s.took() {
		assert.Equal(t, "wtlogin.login", command, "the client must not go online")
	}
	assert.False(t, s.c.Online.Load())
}

// The running client takes the token of a login that another client has made.
func TestZoneIsAskedAgainAfterANewLogin(t *testing.T) {
	s := newQQStandIn(t)
	s.accepted = "SECRET3"
	assert.False(t, s.c.ZoneRefused())
	assert.False(t, zoneAsks["feed"](t, s.c))
	assert.True(t, s.c.ZoneRefused())

	s.exchange = func(number int) (byte, []byte) { return 0, loginKeys(number, "SECRET3") }
	s.zone = func(req *http.Request) string {
		if strings.HasSuffix(req.Header.Get("Cookie"), "SECRET3;") {
			return zoneAccepts
		}
		return zoneRefuses
	}
	s.c.Disconnect()
	require.NoError(t, s.c.TokenLogin(s.c.GenToken()))
	assert.True(t, s.c.Online.Load())
	assert.False(t, s.c.ZoneRefused())
	assert.True(t, zoneAsks["feed"](t, s.c))
}
