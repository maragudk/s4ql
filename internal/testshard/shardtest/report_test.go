package main

import (
	"strings"
	"testing"

	"maragu.dev/is"
)

func TestReport(t *testing.T) {
	tests := []struct {
		name, events, out string
		passed, none      bool
		times             int
	}{
		{
			name: "should print the package alone if it passed, and give the times",
			events: `{"Action":"start","Package":"p"}
{"Action":"output","Package":"p","Output":"-test.shuffle 17\n"}
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"output","Package":"p","Test":"TestA","Output":"=== RUN   TestA\n"}
{"Action":"output","Package":"p","Test":"TestA","Output":"    a_test.go:1: log\n"}
{"Action":"output","Package":"p","Test":"TestA","Output":"--- PASS: TestA (1.50s)\n"}
{"Action":"pass","Package":"p","Test":"TestA","Elapsed":1.5}
{"Action":"output","Package":"p","Output":"PASS\n"}
{"Action":"output","Package":"p","Output":"ok  \tp\t1.6s\n"}
{"Action":"pass","Package":"p","Elapsed":1.6}
`,
			out: "ok  \tp\t1.6s\n", passed: true, times: 1,
		},
		{
			name: "should print what a test that failed printed, and the seed of the order",
			events: `{"Action":"output","Package":"p","Output":"-test.shuffle 17\n"}
{"Action":"output","Package":"p","Test":"TestA/a","Output":"    a_test.go:1: wrong\n"}
{"Action":"output","Package":"p","Test":"TestB","Output":"    b_test.go:1: log\n"}
{"Action":"fail","Package":"p","Test":"TestA/a","Elapsed":1}
{"Action":"pass","Package":"p","Test":"TestB","Elapsed":1}
{"Action":"fail","Package":"p","Elapsed":1.6}
`,
			out: "    a_test.go:1: wrong\n-test.shuffle 17\n", times: 1,
		},
		{
			name: "should print what a test printed that had not ended, such as at a timeout",
			events: `{"Action":"output","Package":"p","Test":"TestA","Output":"    a_test.go:1: log\n"}
{"Action":"output","Package":"p","Test":"TestA","Output":"panic: test timed out after 20m0s\n"}
{"Action":"output","Package":"p","Output":"FAIL\tp\t1200s\n"}
{"Action":"fail","Package":"p","Elapsed":1200}
`,
			out: "FAIL\tp\t1200s\n    a_test.go:1: log\npanic: test timed out after 20m0s\n",
		},
		{
			name: "should print why a build failed, and what is no event",
			events: `{"ImportPath":"p","Action":"build-output","Output":"a.go:1: undefined: x\n"}
{"ImportPath":"p","Action":"build-fail"}
FAIL p [setup failed]
{"Action":"fail","Package":"p","Elapsed":0}
`,
			out: "a.go:1: undefined: x\nFAIL p [setup failed]\n",
		},
		{
			name: "should say that no test ran",
			events: `{"Action":"output","Package":"p","Output":"ok  \tp\t0.1s [no tests to run]\n"}
{"Action":"pass","Package":"p","Elapsed":0.1}
`,
			out: "ok  \tp\t0.1s [no tests to run]\n", passed: true, none: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var out strings.Builder
			r, err := report(strings.NewReader(test.events), &out)
			is.NotError(t, err)
			is.Equal(t, test.out, out.String())
			is.Equal(t, test.passed, r.passed)
			is.Equal(t, test.none, r.none)
			is.Equal(t, test.times, len(r.times))
		})
	}
}
