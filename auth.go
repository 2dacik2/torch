package main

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
)

const (
	msDevice = "https://login.microsoftonline.com/consumers/oauth2/v2.0/devicecode"
	msToken  = "https://login.microsoftonline.com/consumers/oauth2/v2.0/token"
	msScope  = "XboxLive.signin offline_access"
)

type account struct {
	Name    string    `json:"name"`
	UUID    string    `json:"uuid"`
	XUID    string    `json:"xuid"`
	Token   string    `json:"token"`
	Expires time.Time `json:"expires"`
	Refresh string    `json:"refresh"`
}

type deviceCode struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	URL        string `json:"verification_uri"`
	ExpiresIn  int    `json:"expires_in"`
	Interval   int    `json:"interval"`
}

type msTokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
}

type apiError struct {
	Status int
	Code   string
	XErr   int64
	Body   string
}

func (e *apiError) Error() string {
	switch {
	case e.XErr == 2148916233:
		return "у этого аккаунта Microsoft нет профиля Xbox: зайдите один раз на xbox.com и создайте его"
	case e.XErr == 2148916235:
		return "Xbox Live недоступен в стране этого аккаунта"
	case e.XErr == 2148916236 || e.XErr == 2148916237 || e.XErr == 2148916238:
		return "аккаунт детский: взрослый должен добавить его в семейную группу Microsoft"
	case strings.Contains(e.Body, "Invalid app registration"):
		return "Mojang ещё не одобрила ваш Client ID: подайте заявку на aka.ms/mce-reviewappid"
	case e.Code == "unauthorized_client" || e.Code == "invalid_client":
		return "Microsoft не принимает этот Client ID: проверьте его и включите «Allow public client flows»"
	}
	if e.Code != "" {
		return fmt.Sprintf("вход не удался (%s)", e.Code)
	}
	return fmt.Sprintf("вход не удался (код %d)", e.Status)
}

func call(ctx context.Context, method, u, contentType string, body []byte, bearer string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode/100 != 2 {
		e := &apiError{Status: res.StatusCode, Body: string(b)}
		var d struct {
			Error string `json:"error"`
			XErr  int64  `json:"XErr"`
		}
		json.Unmarshal(b, &d)
		e.Code, e.XErr = d.Error, d.XErr
		return e
	}
	return json.Unmarshal(b, out)
}

func postForm(ctx context.Context, u string, v url.Values, out any) error {
	return call(ctx, "POST", u, "application/x-www-form-urlencoded", []byte(v.Encode()), "", out)
}

func postJSON(ctx context.Context, u string, v, out any) error {
	b, _ := json.Marshal(v)
	return call(ctx, "POST", u, "application/json", b, "", out)
}

func startLogin(ctx context.Context, clientID string) (d deviceCode, err error) {
	err = postForm(ctx, msDevice, url.Values{"client_id": {clientID}, "scope": {msScope}}, &d)
	return
}

func waitLogin(ctx context.Context, clientID string, d deviceCode) (*account, error) {
	every := time.Duration(max(d.Interval, 5)) * time.Second
	deadline := time.Now().Add(time.Duration(d.ExpiresIn) * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(every):
		}
		var t msTokens
		err := postForm(ctx, msToken, url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"client_id":   {clientID},
			"device_code": {d.DeviceCode},
		}, &t)
		var ae *apiError
		if errors.As(err, &ae) {
			switch ae.Code {
			case "authorization_pending":
				continue
			case "slow_down":
				every += 5 * time.Second
				continue
			case "authorization_declined":
				return nil, errors.New("вход отменён")
			}
			return nil, err
		}
		if err != nil {
			continue // a network blip; the code is still valid
		}
		return minecraftLogin(ctx, t)
	}
	return nil, errors.New("код для входа устарел, попробуйте ещё раз")
}

func refreshLogin(ctx context.Context, clientID string, a *account) (*account, error) {
	var t msTokens
	err := postForm(ctx, msToken, url.Values{
		"grant_type": {"refresh_token"}, "client_id": {clientID},
		"refresh_token": {a.Refresh}, "scope": {msScope},
	}, &t)
	if err != nil {
		return nil, err
	}
	return minecraftLogin(ctx, t)
}

type xboxToken struct {
	Token  string
	Claims struct {
		XUI []struct {
			UHS string `json:"uhs"`
			XID string `json:"xid"`
		} `json:"xui"`
	} `json:"DisplayClaims"`
}

func minecraftLogin(ctx context.Context, t msTokens) (*account, error) {
	var xbl, xsts xboxToken
	err := postJSON(ctx, "https://user.auth.xboxlive.com/user/authenticate", map[string]any{
		"Properties":   map[string]any{"AuthMethod": "RPS", "SiteName": "user.auth.xboxlive.com", "RpsTicket": "d=" + t.Access},
		"RelyingParty": "http://auth.xboxlive.com", "TokenType": "JWT",
	}, &xbl)
	if err != nil {
		return nil, err
	}
	err = postJSON(ctx, "https://xsts.auth.xboxlive.com/xsts/authorize", map[string]any{
		"Properties":   map[string]any{"SandboxId": "RETAIL", "UserTokens": []string{xbl.Token}},
		"RelyingParty": "rp://api.minecraftservices.com/", "TokenType": "JWT",
	}, &xsts)
	if err != nil {
		return nil, err
	}
	if len(xsts.Claims.XUI) == 0 {
		return nil, errors.New("Xbox Live вернул неполный ответ")
	}
	var mc struct {
		Access  string `json:"access_token"`
		Expires int    `json:"expires_in"`
	}
	err = postJSON(ctx, "https://api.minecraftservices.com/authentication/login_with_xbox", map[string]any{
		"identityToken": "XBL3.0 x=" + xsts.Claims.XUI[0].UHS + ";" + xsts.Token,
	}, &mc)
	if err != nil {
		return nil, err
	}
	var prof struct{ ID, Name string }
	err = call(ctx, "GET", "https://api.minecraftservices.com/minecraft/profile", "", nil, mc.Access, &prof)
	var ae *apiError
	if errors.As(err, &ae) && ae.Status == 404 {
		return nil, errors.New("на этом аккаунте не куплена Minecraft: Java Edition")
	}
	if err != nil {
		return nil, err
	}
	return &account{Name: prof.Name, UUID: prof.ID, XUID: xsts.Claims.XUI[0].XID, Token: mc.Access,
		Expires: time.Now().Add(time.Duration(mc.Expires) * time.Second), Refresh: t.Refresh}, nil
}
