# Extend the preview helper's raw-target allowlist only. Authorization still
# terminates at the same Go listener as local requests.
$proxy = Join-Path $share 'proxy.go'
$proxyText = [IO.File]::ReadAllText($proxy)
$anchor = 'if (r.Method == http.MethodGet && r.RequestURI == "/v1/models")'
if (!$proxyText.Contains($anchor)) { throw 'Share proxy anchor moved' }
$proxyText = $proxyText.Replace('"strconv"', '"strconv"' + "`n`t" + '"regexp"').Replace($anchor, @'
if (r.RequestURI == "/mcp" && (r.Method == "POST" || r.Method == "GET" || r.Method == "DELETE")) ||
            (r.Method == http.MethodGet && imageRead.MatchString(r.RequestURI)) ||
            (r.Method == http.MethodPost && imageWrite.MatchString(r.RequestURI)) ||
            (r.Method == http.MethodGet && r.RequestURI == "/v1/wake/status") ||
            (r.Method == http.MethodGet && r.RequestURI == "/v1/models")
'@)
$proxyText += @'

var imageRead = regexp.MustCompile(`^/v1/images(?:/[0-9a-f]{32}(?:/output)?)?$`)
var imageWrite = regexp.MustCompile(`^/v1/images(?:/[0-9a-f]{32}/cancel)?$`)
'@
$replace[$proxy] = Join-Path $overlayDir 'proxy.go'
[IO.File]::WriteAllText($replace[$proxy], $proxyText, $utf8)

# Explicit, one-process interactive reauthorization. Keep the inherited
# environment checks and the managed private pipe requirement.
$main = Join-Path $share 'main_windows.go'
$text = [IO.File]::ReadAllText($main)
$anchor = 'var console *os.File'
if (!$text.Contains($anchor)) { throw 'Share login anchor moved' }
$text = $text.Replace('func main() {', 'var reauth = flag.Bool("preview-reauth", false, "request interactive login")'+"`nfunc main() {").Replace($anchor, @'
if *reauth {
        if !private || !managed { return errors.New("private launcher required") }
        if err := os.Setenv("TSNET_FORCE_LOGIN", "1"); err != nil { return err }
    }
    var console *os.File
'@)
$replace[$main] = Join-Path $overlayDir 'main_windows.go'
[IO.File]::WriteAllText($replace[$main], $text, $utf8)
