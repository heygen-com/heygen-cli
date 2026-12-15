package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A display name the API could return, written as JSON: colour, a window
// title, a C1 control, DEL and a line break that would start a second line.
const loginHostileJSON = `a\u001b[31mb\u001b]0;t\u0007c\u009bd\u007fe\nLogged in as someone-else`

const loginHostileShown = `Logged in as a\x1b[31mb\x1b]0;t\x07c\x9bd\x7fe\x0aLogged in as someone-else` + "\n"

// loginHostileBodies puts the name in each field the "Logged in as" line can
// come from, with the fields that rank above it left empty.
var loginHostileBodies = map[string]string{
	"email":      `{"data":{"email":"` + loginHostileJSON + `","username":"u"}}`,
	"first_name": `{"data":{"first_name":"` + loginHostileJSON + `","username":"u"}}`,
	"last_name":  `{"data":{"last_name":"` + loginHostileJSON + `","username":"u"}}`,
	"username":   `{"data":{"username":"` + loginHostileJSON + `"}}`,
}

func assertLoginLineShowsControls(t *testing.T, res cmdResult) {
	t.Helper()
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0\nstderr: %q\nstdout: %q", res.ExitCode, res.Stderr, res.Stdout)
	}
	for _, control := range []string{"\x1b", "\x07", "\u009b", "\x7f", "\r"} {
		if strings.Contains(res.Stderr, control) {
			t.Fatalf("raw control %q reached the terminal:\n%q", control, res.Stderr)
		}
	}
	if !strings.Contains(res.Stderr, loginHostileShown) {
		t.Fatalf("want the name on one line with its controls shown as text, got:\n%q", res.Stderr)
	}
	lines := 0
	for _, line := range strings.Split(res.Stderr, "\n") {
		if strings.HasPrefix(line, "Logged in as ") {
			lines++
		}
	}
	if lines != 1 {
		t.Fatalf("want one line starting with \"Logged in as\", got %d:\n%q", lines, res.Stderr)
	}
}

func TestAuthLogin_APIKey_LoggedInLineShowsControlsAsText(t *testing.T) {
	for field, body := range loginHostileBodies {
		t.Run(field, func(t *testing.T) {
			t.Setenv("HEYGEN_CONFIG_DIR", t.TempDir())
			srv, _ := usersMeServerForKey(t, "hg_test_key", body)
			assertLoginLineShowsControls(t, runCommandWithInput(t, srv.URL, "", strings.NewReader("hg_test_key\n"),
				"auth", "login", "--api-key"))
		})
	}
}

func TestAuthLogin_Device_LoggedInLineShowsControlsAsText(t *testing.T) {
	for field, body := range loginHostileBodies {
		t.Run(field, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/device":
					_, _ = w.Write([]byte(`{"device_code":"device-secret","user_code":"ABCD-EFGH","verification_uri":"http://` +
						r.Host + `/verify","expires_in":600,"interval":1}`))
				case "/token":
					_, _ = w.Write([]byte(`{"access_token":"access","refresh_token":"refresh","expires_in":3600,"scope":"openid profile","token_type":"Bearer"}`))
				case "/v3/users/me":
					_, _ = w.Write([]byte(body))
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
				}
			}))
			defer server.Close()

			t.Setenv("HEYGEN_CONFIG_DIR", t.TempDir())
			assertLoginLineShowsControls(t, runDeviceLoginForTest(t, deviceLoginConfig{
				ClientID:               "device-client",
				DeviceAuthorizationURL: server.URL + "/device",
				TokenURL:               server.URL + "/token",
				RevokeURL:              server.URL + "/revoke",
				UsersMeBaseURL:         server.URL,
				Resource:               server.URL,
				Attended:               func() bool { return true },
				Sleep:                  func(context.Context, time.Duration) error { return nil },
			}))
		})
	}
}

func TestAuthLogin_Browser_LoggedInLineShowsControlsAsText(t *testing.T) {
	for field, body := range loginHostileBodies {
		t.Run(field, func(t *testing.T) {
			t.Setenv("HEYGEN_CONFIG_DIR", t.TempDir())
			t.Setenv("HEYGEN_API_KEY", "")
			idp := newFakeIdP(t)
			usersMe := fakeUsersMeServer(t, body)
			assertLoginLineShowsControls(t, runOAuthLoginForTest(t, oauthLoginConfig{
				AuthorizeURL: "http://127.0.0.1:1/oauth/authorize",
				TokenURL:     idp.server.URL + "/v1/oauth/token",
				OpenBrowser: func(authURL string) error {
					go hitBrowserCallbackAfter(t, idp.expectedCode, authURL)
					return nil
				},
				UsersMeBaseURL: usersMe.URL,
				Now:            time.Now,
			}))
		})
	}
}

func TestAuthLogin_Device_OpenLineShowsControlsAsText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/device":
			_, _ = w.Write([]byte(`{"device_code":"device-secret","user_code":"ABCD-EFGH","verification_uri":"http://` +
				r.Host + `/verify\u009b31m","expires_in":600,"interval":1}`))
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"access","refresh_token":"refresh","expires_in":3600,"scope":"openid profile","token_type":"Bearer"}`))
		case "/v3/users/me":
			_, _ = w.Write([]byte(`{"data":{"email":"device@example.com"}}`))
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	}))
	defer server.Close()

	t.Setenv("HEYGEN_CONFIG_DIR", t.TempDir())
	res := runDeviceLoginForTest(t, deviceLoginConfig{
		ClientID:               "device-client",
		DeviceAuthorizationURL: server.URL + "/device",
		TokenURL:               server.URL + "/token",
		RevokeURL:              server.URL + "/revoke",
		UsersMeBaseURL:         server.URL,
		Resource:               server.URL,
		Attended:               func() bool { return true },
		Sleep:                  func(context.Context, time.Duration) error { return nil },
	})
	if strings.Contains(res.Stderr, "\u009b") {
		t.Fatalf("raw control reached the terminal:\n%q", res.Stderr)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stderr, `/verify\x9b31m`) {
		t.Fatalf("want the address with its control shown as text, got:\n%q", res.Stderr)
	}
}
