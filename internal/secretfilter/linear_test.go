package secretfilter_test

import (
	"errors"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

// TestTextLinearOnAdversarialInput runs 4 MiB inputs built to make the
// connection_string, secret and high_entropy stages rescan text (repeated
// keys and separators, unclosed quotes, schemes, long runs). A quadratic
// scan of 4 MiB takes hours; the bound is far above a linear run and far
// below that, so a slow machine does not fail it.
func TestTextLinearOnAdversarialInput(t *testing.T) {
	if testing.Short() {
		t.Skip("4 MiB inputs")
	}
	const limit = 20 * time.Second
	units := map[string]string{
		"repeated keys":                 "password=",
		"nested keys in one value":      "{token:",
		"repeated secret pairs":         "key: ",
		"unclosed quotes":               `"password":"`,
		"unclosed escaped quotes":       `\"token\":\"\\`,
		"escaped quotes in a value":     `\\\"`,
		"colons":                        "a:",
		"encoded separators":            "token%3A%22",
		"schemes":                       "Authorization: Basic ",
		"url prefixes":                  "x://:p@",
		"url prefixes without at":       "a://b:c",
		"connection keys":               ";Pwd=",
		"unclosed connection quotes":    "Pwd=\"",
		"unclosed connection braces":    "Pwd={",
		"base64 runs with slashes":      "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY=",
		"interior equals":               "a=",
		"escapes before runs":           `\n0123456789abcdef`,
		"hex runs between dots":         "9f86d081884c7d659a2feaa0c55ad015.",
		"one long base64 run":           "wJalrXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY019",
		"one long run split at slashes": "a-/",
		// ADR 0013 §3–§5: bracket, cookie and marker values.
		"nested lone braces":                "pwd: { ",
		"nested lone brackets":              "password: [ ",
		"lone braces before strings":        `password: {"a":`,
		"lone braces before escaped quotes": `password: {\"a\":`,
		"brackets inside strings":           `token: { "password: { `,
		"cookie keys":                       "cookie=",
		"cookie lines":                      "Cookie: a=b; ",
		"schemes before quoted values":      `token=Basic "`,
		"marker runs":                       "password=[REDACTED:secret]",
		"braced markers":                    "Pwd={[REDACTED:secret]",
		// 0012 §11: a quoted value runs to its closing quote across lines.
		"quoted values across lines":        "password: \"\n",
		"single quoted values across lines": "token: '\n",
		"schemes before quoted lines":       "token=Basic '\n",
		"quoted connection values":          ";Pwd='\n",
		"quoted azure values":               "AccountKey=\"\n",
		"schemes with quoted params":        "Bearer a='\n",
		"schemes with params":               "Bearer a=b=",
		"marker users":                      "x://eyJa.b.c:",
		// ADR 0013 §1, §5 and the basic_auth search.
		"quoted keys":               `"a b"=> `,
		"escaped quoted keys":       `\"a b\": `,
		"quotes before separators":  `a b"=`,
		"bracket keys":              "x[a][0]=",
		"brackets before brackets":  "[a]",
		"closers before separators": "a]=",
		"encoded bracket keys":      "x%5Ba%5D%3D",
		"schemes as values":         "Basic ",
		"schemes in values":         "Basic a/basic ",
		"hex segments":              "/" + "9f86d081884c7d659a2feaa0c55ad015",
		// The walk goes on inside a quoted value of a secret key.
		"keys inside quoted values":   `password="a token=`,
		"quoted values inside quoted": `password="password="`,
		"escaped quoted inside":       `pwd=\"a pwd=\"`,
		"brackets inside quoted":      `pwd='{a pwd=[`,
		// A nested value runs on past the closing quote of the value around
		// it, and plain keys after closing brackets (ADR 0013 §5).
		"values past closing quotes":    `password: "a token: 'b" `,
		"cookies past closing quotes":   `pwd="a Cookie: b="c"; `,
		"escaped values past quotes":    `pwd=\"a pwd='b\" `,
		"cookies past word quotes":      "token='a cookie: it's; ",
		"brackets past one-line quotes": `pin="x secret: [1" `,
		"closers before keys":           "a]]]=",
		"digit brackets before keys":    "[0][ ]=",
		"encoded digit brackets":        "%5D%5B1%5D=",
		"markers before closers":        "[REDACTED:secret]]=",
		"quoted keys in brackets":       `x['a:b']=`,
		"separators inside brackets":    "[a:password]=",
		"lower case runs before marks":  "password]x[REDACTED:secret",
	}
	for name, unit := range units {
		in := strings.Repeat(unit, secretfilter.MaxInput/len(unit))
		start := time.Now()
		if _, err := secretfilter.Text(in, secretfilter.Options{}); err != nil {
			t.Fatalf("%s: Text: %v", name, err)
		}
		if d := time.Since(start); d > limit {
			t.Errorf("%s: Text took %v on 4 MiB, want under %v", name, d, limit)
		} else {
			t.Logf("%s: %v", name, d)
		}
	}
}

// TestJSONLinearOnAdversarialInput runs 4 MiB documents built to stress the
// JSON pass: deep nesting, many keys, one huge string and many small
// strings. It bounds the time like the Text test above, and the peak heap
// in use during the call, so a pass that buffered or rescanned the document
// per key, string or level would fail. It logs both, and the bytes
// allocated, for each input.
func TestJSONLinearOnAdversarialInput(t *testing.T) {
	if testing.Short() {
		t.Skip("4 MiB inputs")
	}
	const (
		limit   = 20 * time.Second
		maxPeak = 256 << 20 // bytes of heap objects, unswept garbage included
		depth   = 10000     // the decoder's nesting limit
	)
	long := strings.Repeat("k", 64)
	tool := secretfilter.Options{ToolOutput: true, Identifiers: []string{"a.a", "guid", "x"}}
	n := secretfilter.MaxInput
	tests := []struct {
		name    string
		in      string
		o       secretfilter.Options
		invalid bool
	}{
		// The decoder refuses nesting deeper than 10,000 levels (its limit,
		// the same as json.Valid), so deep inputs are repeated at the limit.
		{name: "deep arrays, repeated", in: list("[", nested("[", "", "]", 2*(depth-1)), "]", n)},
		{name: "deep objects, repeated", in: list("[", nested(`{"a":`, "1", "}", 6*(depth-1)+1), "]", n)},
		{name: "deep objects with identifiers, repeated", in: list("[", nested(`{"a":`, `"x"`, "}", 6*(depth-1)+3), "]", n), o: tool},
		{name: "deep objects with long keys and identifiers, repeated",
			in: list("[", nested(`{"`+long+`":`, `"x"`, "}", (len(long)+4)*(depth-1)+3), "]", n), o: tool},
		{name: "deep arrays in secret values, repeated", in: list("{", `"password":`+nested("[", "", "]", 2*(depth-1)), "}", n)},
		{name: "deep objects in secret values, repeated", in: list("{", `"password":`+nested(`{"a":`, "1", "}", 6*(depth-1)+1), "}", n)},
		{name: "arrays over the depth limit", in: nested("[", "", "]", n), invalid: true},
		{name: "unclosed arrays", in: strings.Repeat("[", n), invalid: true},
		{name: "unclosed objects", in: strings.Repeat(`{"a":`, n/5), invalid: true},
		{name: "many keys", in: list("{", `"k":1`, "}", n)},
		{name: "many secret keys", in: list("{", `"password":{"a":[1]}`, "}", n)},
		{name: "many secret strings", in: list("{", `"token":"x"`, "}", n)},
		{name: "many identifier keys", in: list("{", `"guid":"x"`, "}", n), o: tool},
		{name: "many random keys", in: list("{", `"wJalrXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY019":0`, "}", n)},
		{name: "many token keys", in: list("{", `"Bearer x":0`, "}", n)},
		{name: "many key=value keys", in: list("{", `"password=x":0`, "}", n)},
		{name: "many secret numbers", in: list("{", `"pin":1`, "}", n)},
		{name: "many keys read whole", in: list("{", `"DB Password[0]%5B1%5D":1`, "}", n)},
		{name: "one huge string of keys", in: `"` + strings.Repeat("password=", (n-2)/9) + `"`},
		{name: "one huge base64 string", in: `"` + strings.Repeat("wJalrXUtnFEMIK7MDENG/bPxRfiCYEXAMPLEKEY", (n-2)/39) + `"`},
		{name: "one huge string of escaped quotes", in: `"` + strings.Repeat(`\"`, (n-2)/2) + `"`},
		{name: "one huge string of unicode escapes", in: `"` + strings.Repeat(`\u0041`, (n-2)/6) + `"`},
		{name: "one huge string of control escapes", in: `"` + strings.Repeat(`\u0001`, (n-2)/6) + `"`},
		{name: "one huge key", in: `{"` + strings.Repeat("ab1", (n-6)/3) + `":1}`},
		{name: "many small strings", in: list("[", `"a"`, "]", n)},
		{name: "many empty strings", in: list("[", `""`, "]", n)},
		{name: "many small secret values", in: list("[", `"password=x"`, "]", n)},
		{name: "many numbers", in: list("[", `1`, "]", n)},
		{name: "many empty objects", in: list("[", `{}`, "]", n)},
	}
	for _, tt := range tests {
		if len(tt.in) > n {
			t.Fatalf("%s: input is %d bytes, over MaxInput", tt.name, len(tt.in))
		}
		raw := []byte(tt.in)
		peak := startHeapPeak()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		_, err := secretfilter.JSON(raw, tt.o)
		d := time.Since(start)
		runtime.ReadMemStats(&after)
		p := peak()
		switch {
		case tt.invalid && !errors.Is(err, secretfilter.ErrInput):
			t.Errorf("%s: JSON error = %v, want ErrInput", tt.name, err)
		case !tt.invalid && err != nil:
			t.Errorf("%s: JSON: %v", tt.name, err)
		}
		if d > limit {
			t.Errorf("%s: JSON took %v on 4 MiB, want under %v", tt.name, d, limit)
		}
		if p > maxPeak {
			t.Errorf("%s: peak heap %d MiB, want under %d MiB", tt.name, p>>20, maxPeak>>20)
		}
		t.Logf("%s: %v, peak heap %d MiB, allocated %d MiB", tt.name, d.Round(time.Millisecond),
			p>>20, (after.TotalAlloc-before.TotalAlloc)>>20)
	}
}

// nested returns open repeated, then inner, then close repeated as many
// times, at most n bytes in all.
func nested(open, inner, closing string, n int) string {
	k := (n - len(inner)) / (len(open) + len(closing))
	return strings.Repeat(open, k) + inner + strings.Repeat(closing, k)
}

// list returns open, item repeated with commas, then closing, at most n
// bytes in all.
func list(open, item, closing string, n int) string {
	k := (n - len(open) - len(closing) + 1) / (len(item) + 1)
	return open + strings.Repeat(item+",", k-1) + item + closing
}

// startHeapPeak runs a garbage collection, then samples the bytes of heap
// objects every millisecond until the returned function is called, which
// stops the sampling and returns the highest sample above the starting
// heap.
func startHeapPeak() func() uint64 {
	runtime.GC()
	sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	read := func() uint64 {
		metrics.Read(sample)
		return sample[0].Value.Uint64()
	}
	base := read()
	stop, done := make(chan struct{}), make(chan uint64)
	go func() {
		highest := base
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			if v := read(); v > highest {
				highest = v
			}
			select {
			case <-stop:
				done <- highest - base
				return
			case <-tick.C:
			}
		}
	}()
	return func() uint64 {
		close(stop)
		return <-done
	}
}
