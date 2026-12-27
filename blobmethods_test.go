package jmap_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"

	"github.com/dayvian-official/jmap"
)

func TestBlobMethods(t *testing.T) {
	for _, hide := range []bool{false, true} { // with and without a seeker
		f := &files{m: map[string][]byte{}, hide: hide}
		srv := newServer(seed(), nil)
		srv.Blobs, srv.Limits.SizeUpload, srv.Limits.SizeResponse = f, 100, 3000
		jmap.RegisterBlobs(srv, jmap.BlobMethods{MaxSize: 60, Lookup: map[string]func(context.Context, jmap.ID, []jmap.ID) (map[jmap.ID][]jmap.ID, error){
			"Node": func(_ context.Context, account jmap.ID, blobs []jmap.ID) (map[jmap.ID][]jmap.ID, error) {
				if account != "a" || len(blobs) != 2 {
					t.Error("asked for", account, blobs)
				}
				return map[jmap.ID][]jmap.ID{"b0": {"n1", "n2"}}, nil
			},
			"Hidden": nil,
		}})
		call := func(methods string) string {
			t.Helper()
			w := post(srv, `{"using":["urn:ietf:params:jmap:core","`+jmap.BlobCapability+`","`+using+`"],"methodCalls":[`+methods+`]}`)
			var out struct {
				R any `json:"methodResponses"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(w.Body)
			}
			b, _ := json.Marshal(out.R, json.Deterministic(true))
			return string(b)
		}
		upload := func(data string) string {
			return `["Blob/upload",{"accountId":"a","create":{"k":{"data":` + data + `}}},"0"]`
		}
		expect(t, send(srv, "GET", "/.well-known/jmap", nil).Body.String(), `"urn:ietf:params:jmap:blob":{}`, `"maxSizeBlobSet":60`, `"maxDataSources":100`)

		// The examples of RFC 9404, sections 4.1.2, 4.2.1 and 4.2.2.
		expect(t, call(`["Blob/upload",{"accountId":"a","create":{"b4":{"data":[{"data:asText":"The quick brown fox jumped over the lazy dog."}],"type":"text/plain"}}},"0"],
			["Blob/upload",{"accountId":"a","create":{"cat":{"data":[{"data:asText":"How"},{"blobId":"#b4","length":7,"offset":3},{"data:asText":"was t"},{"blobId":"#b4","length":1,"offset":1},{"data:asBase64":"YXQ/"}]}}},"1"],
			["Blob/get",{"accountId":"a","ids":["#cat"],"properties":["data:asText","size"]},"2"]`),
			`"created":{"b4":{"id":"b0","size":45,"type":"text/plain"}}`, `"notCreated":null`, `"type":"application/octet-stream"`, `"data:asText":"How quick was that?","id":"b1","size":19`)
		expect(t, call(`["Blob/get",{"accountId":"a","ids":["b0","zz","b0"],"offset":4,"length":9,"properties":["data:asText","digest:sha","digest:sha-256","size"]},"0"]`),
			`"list":[{"data:asText":"quick bro","digest:sha":"QiRAPtfyX8K6tm1iOAtZ87Xj3Ww=","digest:sha-256":"gdg9INW7lwHK6OQ9u0dwDz2ZY/gubi0En0xlFpKt0OA=","id":"b0","size":45}]`, `"notFound":["zz"]`)
		const odd = "VGhlIHF1aWNrIGJyb3duIGZveCBqdW1wZWQgb3ZlciB0aGUggYEgZG9nLg=="
		expect(t, call(upload(`[{"data:asBase64":"`+odd+`"}]`)+`,["Blob/get",{"accountId":"a","ids":["#k"]},"1"],["Blob/get",{"accountId":"a","ids":["#k"],"properties":["data:asText"]},"2"],
			["Blob/get",{"accountId":"a","ids":["#k"],"properties":["data:asBase64"]},"3"],["Blob/get",{"accountId":"a","ids":["#k"],"offset":0,"length":5},"4"],["Blob/get",{"accountId":"a","ids":["#k"],"offset":20,"length":100},"5"]`),
			`[{"data:asBase64":"`+odd+`","id":"b2","isEncodingProblem":true,"size":43}],"notFound":[]},"1"]`, `[{"data:asText":null,"id":"b2","isEncodingProblem":true}],"notFound":[]},"2"]`,
			`[{"data:asBase64":"`+odd+`","id":"b2"}],"notFound":[]},"3"]`, `[{"data:asText":"The q","id":"b2","size":43}]`, `[{"data:asBase64":"anVtcGVkIG92ZXIgdGhlIIGBIGRvZy4=","id":"b2","isEncodingProblem":true,"isTruncated":true,"size":43}]`)
		expect(t, call(`["Blob/get",{"accountId":"a","ids":["b0"],"offset":50},"0"],["Blob/get",{"accountId":"a","ids":["b0"],"offset":45},"1"],["Blob/get",{"accountId":"a","ids":["b0"],"properties":["size"],"offset":9223372036854775807,"length":9223372036854775807},"2"]`),
			`[{"data:asText":"","id":"b0","isTruncated":true,"size":45}]`, `[{"data:asText":"","id":"b0","size":45}]`, `[{"id":"b0","size":45}],"notFound":[]},"2"]`)
		expect(t, call(upload("[]")), `"size":0`)

		files := len(f.m)
		for data, want := range map[string]string{
			`null`: `"properties":["data"]`,
			`[{}]`: `"properties":["data"]`,
			`[{"data:asText":"a","data:asBase64":"YQ=="}]`:                           `"properties":["data"]`,
			`[{"data:asText":"a","offset":1}]`:                                       `"properties":["data"]`,
			`[{"data:asBase64":"YQ"}]`:                                               `"properties":["data"]`,
			`[{"data:asBase64":"YR=="}]`:                                             `"properties":["data"]`,
			`[{"data:asBase64":"YQ=\n="}]`:                                           `"properties":["data"]`,
			`[{"blobId":"b0","offset":40,"length":6}]`:                               `"properties":["data"]`,
			`[{"blobId":"b0","offset":46}]`:                                          `"properties":["data"]`,
			`[{"blobId":"b0","offset":-1}]`:                                          `"properties":["data"]`,
			`[{"blobId":"b0","length":-1}]`:                                          `"properties":["data"]`,
			`[{"blobId":"zz"}]`:                                                      `"notFound":["zz"],"type":"blobNotFound"`,
			`[{"blobId":"b0"},{"blobId":"b0"}]`:                                      `"maxSize":60,"type":"tooLarge"`,
			`[{"data:asText":"` + strings.Repeat("a", 61) + `"}]`:                    `"type":"tooLarge"`,
			`[` + strings.Repeat(`{"data:asText":""},`, 100) + `{"data:asText":""}]`: `"properties":["data"]`,
		} {
			expect(t, call(upload(data)), want, `"created":null`)
		}
		if len(f.m) != files {
			t.Error("a refused file was stored")
		}
		expect(t, call(strings.Replace(upload("[]"), `"accountId":"a"`, `"accountId":"ro"`, 1)), "accountReadOnly")
		for args, want := range map[string]string{
			`"ids":null`:                               "invalidArguments",
			`"ids":["b0"],"offset":-1`:                 "invalidArguments",
			`"ids":["b0"],"properties":["name"]`:       "invalidArguments",
			`"ids":["b0"],"properties":["digest:md5"]`: "invalidArguments",
			`"ids":["1","2","3","4","5","6"]`:          "requestTooLarge",
		} {
			expect(t, call(`["Blob/get",{"accountId":"a",`+args+`},"0"]`), want)
		}

		// One request cannot read without end.
		sources := `[` + strings.Repeat(`{"blobId":"b0","offset":44,"length":1},`, 59) + `{"blobId":"b0","length":1}]`
		got := call(upload(sources))
		if hide {
			expect(t, got, `"type":"requestTooLarge"`)
		} else {
			expect(t, got, `"size":60`)
		}
		var ids []string
		for i := range 5 {
			f.m[fmt.Sprint("a/big", i)] = []byte(strings.Repeat("x", 99))
			ids = append(ids, fmt.Sprintf(`"big%d"`, i))
		}
		expect(t, call(`["Blob/get",{"accountId":"a","ids":[`+strings.Join(ids, ",")+`],"properties":["digest:sha"]},"0"]`), "requestTooLarge")

		expect(t, call(`["Blob/lookup",{"accountId":"a","typeNames":["Node"],"ids":["b0","zz","b0"]},"0"]`), `"list":[{"id":"b0","matchedIds":{"Node":["n1","n2"]}},{"id":"zz","matchedIds":{"Node":[]}}],"notFound":[]`)
		expect(t, call(`["Blob/lookup",{"accountId":"a","typeNames":["Other"],"ids":["b0"]},"0"]`), "unknownDataType")
	}
}
