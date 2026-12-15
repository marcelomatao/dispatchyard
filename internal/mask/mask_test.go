package mask

import (
	"bufio"
	"os"
	"strings"
	"testing"
)

// sample is one fake secret from testdata/corpus.txt.
type sample struct {
	kind   string // the kind its marker must name
	text   string // the line that holds it
	needle string // the part of the secret that must not survive
}

// loadCorpus reads testdata/corpus.txt: kind, text and needle separated by
// tabs, with \n in the text and needle standing for a newline.
func loadCorpus(tb testing.TB) []sample {
	tb.Helper()
	var out []sample
	for _, line := range readLines(tb, "testdata/corpus.txt") {
		fields := strings.Split(line, "\t")
		if len(fields) != 3 {
			tb.Fatalf("corpus line %q: want 3 tab-separated fields, got %d", line, len(fields))
		}
		unescape := func(s string) string { return strings.ReplaceAll(s, `\n`, "\n") }
		out = append(out, sample{kind: fields[0], text: unescape(fields[1]), needle: unescape(fields[2])})
	}
	if len(out) == 0 {
		tb.Fatal("the corpus is empty")
	}
	return out
}

// readLines returns the lines of a testdata file, without blank lines and
// lines starting with #.
func readLines(tb testing.TB, path string) []string {
	tb.Helper()
	f, err := os.Open(path)
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if line := sc.Text(); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	if err := sc.Err(); err != nil {
		tb.Fatal(err)
	}
	return lines
}

// checkMasked fails the test if got still holds the sample's secret or does
// not name its kind.
func checkMasked(t *testing.T, s sample, got string) {
	t.Helper()
	if strings.Contains(got, s.needle) {
		t.Errorf("Mask left the secret %q in:\n%s", s.needle, got)
	}
	if want := "[masked:" + s.kind + "]"; !strings.Contains(got, want) {
		t.Errorf("Mask did not name the kind %s:\n%s", want, got)
	}
}

func TestMaskCorpus(t *testing.T) {
	kinds := map[string]bool{}
	for _, s := range loadCorpus(t) {
		kinds[s.kind] = true
		t.Run(s.kind, func(t *testing.T) {
			checkMasked(t, s, Mask(s.text))
		})
	}
	for _, k := range []string{
		"aws-access-key-id", "aws-secret-key", "github-token", "anthropic-key", "openai-key",
		"slack-token", "google-api-key", "stripe-key", "jwt", "private-key", "url-password",
		"bearer-token", "basic-auth", "password", "credential",
	} {
		if !kinds[k] {
			t.Errorf("the corpus has no sample of kind %s", k)
		}
	}
}

func TestMaskCorpusEmbedded(t *testing.T) {
	wraps := []struct{ before, after string }{
		{"request failed: ", " (retrying in 2s)"},
		{"config loaded {", "} from /etc/dispatchyard.conf"},
		{"first line\n", "\nlast line"},
		{"", ", "},
	}
	for _, s := range loadCorpus(t) {
		for _, w := range wraps {
			t.Run(s.kind, func(t *testing.T) {
				got := Mask(w.before + s.text + w.after)
				checkMasked(t, s, got)
				if !strings.HasPrefix(got, w.before) || !strings.HasSuffix(got, w.after) {
					t.Errorf("Mask changed the text around the secret:\n%s", got)
				}
			})
		}
	}
}

func TestMaskAllCorpusInOneText(t *testing.T) {
	corpus := loadCorpus(t)
	var b strings.Builder
	for _, s := range corpus {
		b.WriteString("saw " + s.text + " in the output\n")
	}
	got := Mask(b.String())
	for _, s := range corpus {
		checkMasked(t, s, got)
	}
}

func TestMaskCleanUnchanged(t *testing.T) {
	for _, line := range readLines(t, "testdata/clean.txt") {
		if got := Mask(line); got != line {
			t.Errorf("Mask changed a line with no secret:\n got %q\nwant %q", got, line)
		}
	}
	all := strings.Join(readLines(t, "testdata/clean.txt"), "\n")
	if got := Mask(all); got != all {
		t.Errorf("Mask changed the clean lines joined into one text:\n%s", got)
	}
}

func TestMaskKeepsContext(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{
			name: "url keeps user and host",
			in:   "dial postgres://app:FAKEpass1@db.example.invalid:5432/app",
			want: "dial postgres://app:[masked:url-password]@db.example.invalid:5432/app",
		},
		{
			name: "assignment keeps the key",
			in:   "DB_PASSWORD=FAKEpass1 next=1",
			want: "DB_PASSWORD=[masked:password] next=1",
		},
		{
			name: "quoted value keeps its quotes",
			in:   `{"client_secret": "FAKE value"}`,
			want: `{"client_secret": "[masked:credential]"}`,
		},
		{
			name: "header keeps its name",
			in:   "Authorization: Bearer FAKEopaque00001",
			want: "Authorization: Bearer [masked:bearer-token]",
		},
		{
			name: "a known shape wins over the generic assignment",
			in:   "token=ghp_FAKEexample000000000000000000000000X",
			want: "token=[masked:github-token]",
		},
		{
			name: "aws secret keeps the key name",
			in:   "aws_secret_access_key = FAKEexampleSECRETkey0000000000000000/+0Z",
			want: "aws_secret_access_key = [masked:aws-secret-key]",
		},
		{
			name: "jwt in a bearer header is named a jwt",
			in: "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJGQUtFIn0." +
				"FAKEsig000000000",
			want: "Authorization: Bearer [masked:jwt]",
		},
		{
			name: "rest of an assignment after a known shape is masked too",
			in:   "token=ghp_FAKEexample000000000000000000000000X.FAKEtail",
			want: "token=[masked:github-token][masked:credential]",
		},
		{
			name: "unterminated private key is masked to the end",
			in:   "key: -----BEGIN EC PRIVATE KEY-----\nMHcFAKEexample",
			want: "key: [masked:private-key]",
		},
		{
			name: "empty text",
			in:   "",
			want: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Mask(tc.in); got != tc.want {
				t.Errorf("Mask(%q)\n got %q\nwant %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestMaskIdempotent(t *testing.T) {
	inputs := readLines(t, "testdata/clean.txt")
	for _, s := range loadCorpus(t) {
		inputs = append(inputs, s.text, "x "+s.text+" y", s.text+s.text)
	}
	for _, in := range inputs {
		once := Mask(in)
		if twice := Mask(once); twice != once {
			t.Errorf("Mask is not idempotent on %q:\n once %q\ntwice %q", in, once, twice)
		}
	}
}

func FuzzMask(f *testing.F) {
	for _, line := range readLines(f, "testdata/clean.txt") {
		f.Add(line)
	}
	for _, s := range loadCorpus(f) {
		f.Add(s.text)
		f.Add("token=" + s.text + ".tail")
	}
	f.Add("password=[masked:x]tail")
	f.Add("a://b:[masked:url-password]@@c")
	f.Fuzz(func(t *testing.T, s string) {
		once := Mask(s)
		if twice := Mask(once); twice != once {
			t.Errorf("Mask is not idempotent on %q:\n once %q\ntwice %q", s, once, twice)
		}
		// Whatever surrounds a secret, it does not survive.
		for _, secret := range []string{
			"ghp_FAKEfuzz000000000000000000000000000Q",
			"password=FAKEfuzzPassw0rd",
			"-----BEGIN PRIVATE KEY-----\nFAKEfuzzKey\n-----END PRIVATE KEY-----",
		} {
			if got := Mask(s + " " + secret + " " + s); strings.Contains(got, "FAKEfuzz") {
				t.Errorf("Mask left a secret between %q:\n%s", s, got)
			}
		}
	})
}
