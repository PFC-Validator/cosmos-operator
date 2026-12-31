package build

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	builderSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	source     = "1111111111111111111111111111111111111111"
	requestID  = "d00944998c1a5501bbc294a943369170b254bf7662e2a73e6e127b7f8662d268"
	imageSum   = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	runList    = `{"total_count":1,"workflow_runs":[{"id":17,"head_repository":{"full_name":"PFC-Validator/heighliner"},"head_branch":"main","display_title":"upgrade-` + requestID + `","head_sha":"` + builderSHA + `","event":"workflow_dispatch","status":"completed","conclusion":"success"}]}`
	empty      = `{"total_count":0,"workflow_runs":[]}`
	artifacts  = `{"total_count":1,"artifacts":[{"id":9,"name":"upgrade-image","expired":false}]}`
)

type roundTrip func(*http.Request) *http.Response

func (fn roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req), nil }

func response(code int, data string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(data)), Header: make(http.Header)}
}

func archive(t *testing.T, fields map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, v := range fields {
		f, err := z.Create(name)
		require.NoError(t, err)
		_, err = io.WriteString(f, v)
		require.NoError(t, err)
	}
	require.NoError(t, z.Close())
	return b.Bytes()
}

func TestEnsure(t *testing.T) {
	t.Parallel()
	zipData := archive(t, map[string]string{"digest.txt": imageSum + "\n", "request.txt": requestID + "\n"})
	for _, tc := range []struct {
		name, runs, head, files, location string
		wantCalls                         int
		fail                              bool
	}{
		{"dispatch", empty, builderSHA, "", "", 3, false},
		{"builder drift", empty, source, "", "", 2, true},
		{"malformed", "{}", "", "", "", 1, true},
		{"pending", strings.Replace(runList, "completed", "queued", 1), "", "", "", 1, false},
		{"failed", strings.Replace(runList, "success", "failure", 1), "", "", "", 1, true},
		{"fork", strings.Replace(runList, "PFC-Validator", "unknown", 1), "", "", "", 1, true},
		{"different workflow revision", strings.Replace(runList, builderSHA, source, 1), "", "", "", 1, true},
		{"expired", runList, "", strings.Replace(artifacts, "false", "true", 1), "", 2, true},
		{"plaintext redirect", runList, "", artifacts, "http://downloads.example.test/a", 3, true},
		{"success", runList, "", artifacts, "https://downloads.example.test/a", 4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count := 0
			client := &http.Client{Transport: roundTrip(func(req *http.Request) *http.Response {
				count++
				if req.URL.Host == "downloads.example.test" {
					require.Empty(t, req.Header.Get("Authorization"))
					require.Empty(t, req.Header.Get("Cookie"))
					return response(200, string(zipData))
				}
				require.Equal(t, "api.github.com", req.URL.Host)
				require.Equal(t, "Bearer testtoken", req.Header.Get("Authorization"))
				switch strings.TrimPrefix(req.URL.Path, "/repos/"+repo) {
				case workflow + "/runs":
					require.Equal(t, builderSHA, req.URL.Query().Get("head_sha"))
					return response(200, tc.runs)
				case "/commits/main":
					return response(200, `{"sha":"`+tc.head+`"}`)
				case workflow + "/dispatches":
					require.Equal(t, "POST", req.Method)
					body, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					require.JSONEq(t, `{"ref":"main","inputs":{"chain":"gaia","commit":"`+source+`","tag":"v30.1.0","request":"`+requestID+`"}}`, string(body))
					return response(204, "")
				case "/actions/runs/17/artifacts":
					return response(200, tc.files)
				case "/actions/artifacts/9/zip":
					r := response(302, "")
					r.Header.Set("Location", tc.location)
					return r
				}
				t.Fatalf("unexpected request: %s", req.URL)
				return nil
			})}
			got, err := Ensure(t.Context(), client, "testtoken", builderSHA, "gaia", "v30.1.0", source)
			require.Equal(t, tc.wantCalls, count)
			if tc.fail {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			if tc.name == "success" {
				require.Equal(t, "ghcr.io/pfc-validator/heighliner/gaia:"+source+"@"+imageSum, got)
			} else {
				require.Empty(t, got)
			}
		})
	}
}

func TestRejectInvalidArchive(t *testing.T) {
	t.Parallel()
	for _, files := range []map[string]string{
		{"digest.txt": "latest", "request.txt": requestID},
		{"digest.txt": imageSum, "request.txt": "other"},
		{"digest.txt": imageSum, "request.txt": requestID, "other": "unexpected"},
		{"digest.txt": imageSum, "../request.txt": requestID},
		{"digest.txt": strings.Repeat("a", 10000), "request.txt": requestID},
	} {
		_, err := verify(archive(t, files), requestID)
		require.Error(t, err)
	}
}
