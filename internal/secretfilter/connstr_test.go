package secretfilter_test

import (
	"testing"

	"github.com/daniel-vuky/ops-copilot/internal/secretfilter"
)

func TestTextConnectionStrings(t *testing.T) {
	t.Parallel()
	c, s := redacted("connection_string"), redacted("secret")
	tests := []struct {
		name string
		in   string
		want string
	}{
		// scheme://user:password@host: only the password is replaced.
		{"postgres url", "postgres://u:p@h/db", "postgres://u:" + c + "@h/db"},
		{"empty user", "redis://:s3cret@cache.example.invalid:6379/0",
			"redis://:" + c + "@cache.example.invalid:6379/0"},
		{"encoded password", "mongodb+srv://app:p%40ss@cluster0.example.invalid/orders",
			"mongodb+srv://app:" + c + "@cluster0.example.invalid/orders"},
		{"email user and unencoded @", "smtp://alerts@example.invalid:pa@ss@smtp.example.invalid:587",
			"smtp://alerts@example.invalid:" + c + "@smtp.example.invalid:587"},
		{"escaped slashes in json text", `"dsn":"postgres:\/\/app:hunter2@db.example.invalid\/orders"`,
			`"dsn":"postgres:\/\/app:` + c + `@db.example.invalid\/orders"`},
		{"url in a sentence", "dial amqp://guest:guest@mq.example.invalid:5672/ failed",
			"dial amqp://guest:" + c + "@mq.example.invalid:5672/ failed"},

		// Password= and Pwd= in key-value connection strings.
		{"password after a semicolon",
			"Server=db.example.invalid;Database=orders;User Id=app;Password=S3cr3t!;Encrypt=true",
			"Server=db.example.invalid;Database=orders;User Id=app;Password=" + c + ";Encrypt=true"},
		{"password first, then a semicolon", "Password=S3cr3t!;Server=db", "Password=" + c + ";Server=db"},
		{"password last", "Server=db; Password = hunter2", "Server=db; Password = " + c},
		{"odbc pwd in braces", "Driver={ODBC Driver 18};Server=db;Uid=app;Pwd={p;w}}x};",
			"Driver={ODBC Driver 18};Server=db;Uid=app;Pwd={" + c + "};"},
		{"quoted pwd with a doubled quote", "Data Source=db;PWD = 'a''b c';",
			"Data Source=db;PWD = '" + c + "';"},
		{"lower case pwd", "server=db;pwd=hunter2", "server=db;pwd=" + c},
		{"escaped quotes in json text", `{"cs":"Server=h;Password=\"p;w\";"}`,
			`{"cs":"Server=h;Password=\"` + c + `\";"}`},
		{"unclosed brace ends at the end of the line", "Server=db;Pwd={p;w\nnext", "Server=db;Pwd={" + c + "\nnext"},
		// A quoted value runs to its closing quote across lines: this
		// stage takes its first line, the secret-key rule the rest.
		{"unclosed quote runs to the end", "Server=db;Password=\"p w\nx", "Server=db;Password=\"" + c + s},
		{"quoted password runs across lines", "Server=db;Password='p\r\nw';x=1",
			"Server=db;Password='" + c + s + "';x=1"},
		{"a password after an unclosed quote", "Server=db;Password=\"a\n;Password=\"p\";",
			"Server=db;Password=\"" + c + s + "\"" + c + "\";"},
		{"a password inside a quoted password on a later line", "Server=db;Password=\"a\n;Password=b\" c",
			"Server=db;Password=\"" + c + s + c + "\" c"},
		{"escaped quoted password ends at the end of the line", "Server=db;Password=\\\"p\nw\\\";",
			"Server=db;Password=\\\"" + c + "\nw\\\";"},
		// The secret-key rule reads no doubled quote, so a doubled quote
		// after the first line end of a quoted password ends the value for
		// it (ADR 0013 §7). When the quote is escaped (\"" after the line
		// end), a second pass reads it the same way and x stays; the other
		// doubled-quote forms are taken by a second pass, see
		// TestTextConnectionStringValueTakenOnASecondPass.
		{"an escaped quote and a quote after the line end", "Server=h;Password=\"a\nb\\\"\"x\";",
			"Server=h;Password=\"" + c + s + "\"x\";"},
		// Outside a connection string a quoted value ends at its first
		// quote: a doubled quote stands for itself only inside one.
		{"a doubled quote after the line end, not a connection string", "x Password=\"a\nb\"\"c\" z",
			"x Password=\"" + s + "\"\"c\" z"},

		// A ':' that belongs to an earlier stage's marker is not the
		// user:password separator: the password starts after the marker.
		{"a token as the user", "https://" + ghClassic + "@git.example.invalid/o/r.git",
			"https://" + redacted("github_token") + "@git.example.invalid/o/r.git"},
		{"text after a token as the user", "https://" + awsKey + "-x@h/p",
			"https://" + redacted("aws_access_key") + "-x@h/p"},
		{"a password after a token as the user", "https://" + awsKey + ":pw@h/p",
			"https://" + redacted("aws_access_key") + ":" + c + "@h/p"},
		{"a password after two tokens as the user", "https://" + awsKey + "," + awsKey + "-x:pw@h/p",
			"https://" + redacted("aws_access_key") + "," + redacted("aws_access_key") + "-x:" + c + "@h/p"},
		{"a password after a later stage's marker", "x://]" + sha1Empty + ".@h",
			"x://]" + redacted("high_entropy") + ".@h"},
		// A marker of a later stage beside other text in the user or the
		// password: the text of the password is replaced, the markers stay
		// (ADR 0013 §5 exempts only a value made wholly of markers).
		{"text after a marker in the password", "mysql://u:" + s + "hunter2@h/db",
			"mysql://u:" + s + c + "@h/db"},
		{"a marker in the user", "mysql://u" + s + ":hunter2@h/db",
			"mysql://u" + s + ":" + c + "@h/db"},
		{"text before a marker in the password", "mysql://u:hunter2" + redacted("high_entropy") + "@h/db",
			"mysql://u:" + c + redacted("high_entropy") + "@h/db"},
		{"text between markers in the password", "x://u:" + s + "a" + s + "b@h",
			"x://u:" + s + c + s + c + "@h"},
		{"markers only in the password", "x://u:" + s + redacted("high_entropy") + "@h",
			"x://u:" + s + redacted("high_entropy") + "@h"},

		// Both forms in one text.
		{"a url as the password value", "Server=db;Password=postgres://u:p@h;",
			"Server=db;Password=" + c + ";"},
		{"a url and a password", "postgres://u:p@h/db?x=1;Password=q;",
			"postgres://u:" + c + "@h/db?x=1;Password=" + c + ";"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertText(t, tt.in, tt.want, secretfilter.Options{})
		})
	}
}

// TestTextURLCutByALaterStage pins the first class of input whose second
// pass changes the output (doc.go): a URL whose user or password held a
// byte that ends it ('/' here) inside text a later stage replaces. The
// first pass reads no URL there; a second pass reads the URL with that
// stage's marker in it and replaces the free text of the password. A third
// pass changes nothing.
func TestTextURLCutByALaterStage(t *testing.T) {
	t.Parallel()
	c, he, s := redacted("connection_string"), redacted("high_entropy"), redacted("secret")
	tests := []struct {
		name          string
		in            string
		first, second string
	}{
		{"an entropy run with a slash in the password", "A://u:!" + awsDocSample + "@h",
			"A://u:!" + he + "@h", "A://u:" + c + he + "@h"},
		{"an entropy run with a slash in the user", "x://u." + awsDocSample + ":pw@h",
			"x://u." + he + ":pw@h", "x://u." + he + ":" + c + "@h"},
		{"a secret value with a slash in the password", "x://u:token=a/b&@h",
			"x://u:token=" + s + "&@h", "x://u:" + c + s + c + "@h"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := mustText(t, tt.in)
			if got != tt.first {
				t.Fatalf("Text(%q)\n got %q\nwant %q", tt.in, got, tt.first)
			}
			if again := mustText(t, got); again != tt.second {
				t.Fatalf("second pass on %q\n got %q\nwant %q", got, again, tt.second)
			}
			if third := mustText(t, tt.second); third != tt.second {
				t.Fatalf("third pass changed %q to %q", tt.second, third)
			}
		})
	}
}

// TestTextConnectionStringValueTakenOnASecondPass pins the second class of
// input whose second pass changes the output (doc.go): a quoted Password=
// or Pwd= value of a connection string that the first pass leaves as
// markers beside text, because the secret-key rule, which reads no doubled
// quote, ended it elsewhere than the connection_string stage did. A later
// pass reads the value with those markers on one line and replaces it
// whole (passes lists each pass until the output is stable), and
// connValueRetaken, the exemption the property and fuzz checks use,
// accepts each change.
func TestTextConnectionStringValueTakenOnASecondPass(t *testing.T) {
	t.Parallel()
	c, s := redacted("connection_string"), redacted("secret")
	tests := []struct {
		name   string
		in     string
		passes []string
	}{
		// A doubled quote after the first line end ends the value for the
		// secret-key rule, so the text after it stays on the first pass
		// (ADR 0013 §7); a second pass reads the quote as doubled.
		{"a doubled quote after the line end", "Server=h;Password=\"a\nb\"\"S3CRET\";", []string{
			"Server=h;Password=\"" + c + s + "\"\"S3CRET\";",
			"Server=h;Password=\"" + c + "\";",
		}},
		{"no semicolon before the key", "x Password=\"a\nb\"\"S3CRET\";", []string{
			"x Password=\"" + s + "\"\"S3CRET\";",
			"x Password=\"" + c + "\";",
		}},
		{"an empty first line", "Server=h;Password=\"\nb\"\"S3CRET\";", []string{
			"Server=h;Password=\"" + s + "\"\"S3CRET\";",
			"Server=h;Password=\"" + c + "\";",
		}},
		{"doubled quotes on the first line too", "Server=h;Password=\"a\"\"b\nc\"\"S3CRET\";", []string{
			"Server=h;Password=\"" + c + s + "\"\"S3CRET\";",
			"Server=h;Password=\"" + c + "\";",
		}},
		{"an escaped quote before the doubled one", "Server=h;Password=\"a\nb\\\"c\"\"S3CRET\";", []string{
			"Server=h;Password=\"" + c + s + "\"\"S3CRET\";",
			"Server=h;Password=\"" + c + "\";",
		}},
		{"a doubled apostrophe after the line end", "Server=h;Pwd='a\r\nb''S3CRET';", []string{
			"Server=h;Pwd='" + c + s + "''S3CRET';",
			"Server=h;Pwd='" + c + "';",
		}},
		// Each later line that holds a doubled quote takes one more pass.
		{"doubled quotes on two later lines", "Server=h;Password=\"a\nb\"\"c\nd\"\"S3CRET\";", []string{
			"Server=h;Password=\"" + c + s + "\"\"c\nd\"\"S3CRET\";",
			"Server=h;Password=\"" + c + s + "\"\"S3CRET\";",
			"Server=h;Password=\"" + c + "\";",
		}},
		{"a cookie after the doubled quote", "Server=h;Password=\"a\nb\"\"c\ncookie: q\" sid=S3CRET", []string{
			"Server=h;Password=\"" + c + s + "\"\"c\ncookie: " + s,
			"Server=h;Password=\"" + c + s,
		}},
		// A doubled quote that is an empty string on a later line: the
		// secret-key rule still reads the quoted value after it, whose key
		// is outside the password, on the first pass.
		{"an empty logfmt string after an unclosed password",
			"conn: Server=db;User=sa;Password=\"abc\nlevel=warn msg=\"\" api_key=\"S3CRET\"\n", []string{
				"conn: Server=db;User=sa;Password=\"" + c + s + "\"\" api_key=\"" + s + "\"\n",
				"conn: Server=db;User=sa;Password=\"" + c + "\"" + s + "\"\n",
			}},
		{"a quoted key after the doubled quote", "Server=h;Password=\"\n\"\"password\":\"S3CRET\"", []string{
			"Server=h;Password=\"" + s + "\"\"password\":\"" + s + "\"",
			"Server=h;Password=\"" + c + "\":\"" + s + "\"",
		}},
		{"an empty string in apostrophes", ";Pwd='abc\nname='' token='S3CRET' x", []string{
			";Pwd='" + c + s + "'' token='" + s + "' x",
			";Pwd='" + c + "'" + s + "' x",
		}},
		// A quote the secret-key rule reads as escaped, in a value this
		// stage does not take (a lone backslash, or no ';' after it).
		{"a doubled quote after a lone backslash", "Server=h;Password=\"\\\"a\"\"S3CRET\";", []string{
			"Server=h;Password=\"" + s + "\"\"S3CRET\";",
			"Server=h;Password=\"" + c + "\";",
		}},
		{"a doubled apostrophe after a lone backslash", `;Pwd='\']=\'''`, []string{
			";Pwd='" + s + "''",
			";Pwd='" + c,
		}},
		{"an escaped quote inside the value", `password=" \"key'x""'";`, []string{
			`password="` + s + `""'";`,
			`password="` + c + `";`,
		}},
		// A value this stage skipped on the first pass, inside an earlier
		// Password= value it read and did not take, whose key the
		// secret-key rule replaced as part of another value; the
		// secret-key rule reads an empty value before the doubled quote.
		{"a value inside a password value not taken", ` key="password="""Basic ;Pwd='''`, []string{
			` key="` + s + `"""Basic ;Pwd='''`,
			` key="` + s + `"""Basic ;Pwd='` + c,
		}},
		// An authentication scheme keeps its word on the first pass, and a
		// second pass finds the ';' after the value where it ends it.
		{"a scheme before an escaped quote", `password="Digest \"";`, []string{
			`password="Digest ` + s + `";`,
			`password="` + c + `";`,
		}},
		{"a scheme before the line end", "password=\"Basic \nx\";", []string{
			"password=\"Basic " + s + "\";",
			"password=\"" + c + "\";",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := mustText(t, tt.in)
			for k, want := range tt.passes {
				if got != want {
					t.Fatalf("pass %d on %q\n got %q\nwant %q", k+1, tt.in, got, want)
				}
				next := mustText(t, got)
				if k == len(tt.passes)-1 {
					if next != got {
						t.Fatalf("pass %d changed %q to %q", k+2, got, next)
					}
					break
				}
				if !connValueRetaken(got, next) {
					t.Errorf("connValueRetaken(%q, %q) = false, want true", got, next)
				}
				got = next
			}
		})
	}
}

// mustText returns Text(in) with no Options, failing the test on an error.
func mustText(t *testing.T, in string) string {
	t.Helper()
	out, err := secretfilter.Text(in, secretfilter.Options{})
	if err != nil {
		t.Fatalf("Text(%q): %v", in, err)
	}
	return out
}

func TestTextConnectionStringsLeaveOtherText(t *testing.T) {
	t.Parallel()
	tests := []string{
		"https://example.invalid/path",
		"http://host.example.invalid:8080/a@b",
		"see http://host.example.invalid:8080?x=a@b",
		"https://user@example.invalid/",
		"Server=db;Database=orders;User Id=app",
		"Password=;Server=db",
		`Server=db;Password=\`,
	}
	for _, in := range tests {
		assertText(t, in, in, secretfilter.Options{})
	}
}

// TestTextPasswordOutsideConnectionString shows the boundary between the
// two kinds: password=… with no ';' around it is the secret-key rule's.
func TestTextPasswordOutsideConnectionString(t *testing.T) {
	t.Parallel()
	assertText(t, "login failed, password=hunter2 user=bob",
		"login failed, password="+redacted("secret")+" user=bob", secretfilter.Options{})
}
