# Default mode only reads the public health and API descriptions.
[CmdletBinding()]
param([Parameter(Mandatory)][uri]$BaseUrl, [switch]$Assessment)
$ErrorActionPreference = 'Stop'
if (!$BaseUrl.IsAbsoluteUri -or $BaseUrl.UserInfo -or $BaseUrl.Query -or $BaseUrl.Fragment -or
    $BaseUrl.AbsolutePath -ne '/' -or !($BaseUrl.Scheme -eq 'https' -or
    ($BaseUrl.IsLoopback -and $BaseUrl.Scheme -eq 'http'))) { throw 'Use a trusted HTTPS origin or loopback HTTP' }
Add-Type -AssemblyName System.Net.Http
$handler = [Net.Http.HttpClientHandler]::new()
$handler.AllowAutoRedirect = $false
$client = [Net.Http.HttpClient]::new($handler)
$client.BaseAddress = $BaseUrl
$client.Timeout = [TimeSpan]::FromSeconds(15)
$utf8 = [Text.Encoding]::UTF8

function Invoke-TomatoRequest {
    param([string]$Path, [string]$Token, $Body, [hashtable]$Headers = @{},
          [int]$Expected = 200, [switch]$Post, [switch]$Stream, [switch]$Html, [switch]$ProbeLimit)
    $verb = if ($Post -or $null -ne $Body) { 'POST' } else { 'GET' }
    $req = [Net.Http.HttpRequestMessage]::new([Net.Http.HttpMethod]::new($verb), $Path)
    $res = $null
    try {
        if ($Token) { $req.Headers.Authorization = [Net.Http.Headers.AuthenticationHeaderValue]::new('Bearer',$Token) }
        foreach ($name in $Headers.Keys) { $req.Headers.Add($name,[string]$Headers[$name]) }
        if ($null -ne $Body) {
            if ($Body -isnot [string]) { $Body = ConvertTo-Json -Compress -Depth 5 $Body }
            $req.Content = [Net.Http.StringContent]::new($Body,$utf8,'application/json')
        }
        $mode = if ($Stream) { 'ResponseHeadersRead' } else { 'ResponseContentRead' }
        $res = $client.SendAsync($req,[Net.Http.HttpCompletionOption]$mode).GetAwaiter().GetResult()
        if ($ProbeLimit -and [int]$res.StatusCode -eq 429) {
            if ($res.Headers.RetryAfter.Delta.TotalSeconds -lt 1) { throw 'Missing Retry-After' }
            return $true
        }
        if ([int]$res.StatusCode -ne $Expected) { throw "HTTP $([int]$res.StatusCode), expected $Expected" }
        if ($Stream) {
            if ($res.Content.Headers.ContentType.MediaType -ne 'text/event-stream') { throw 'Unexpected stream type' }
            $open = $res
            $res = $null
            return $open
        }
        if ($Expected -ge 400 -or $Expected -eq 204) { return }
        $data = $res.Content.ReadAsStringAsync().GetAwaiter().GetResult()
        if ($Html) {
            if ($res.Content.Headers.ContentType.MediaType -ne 'text/html' -or !$data) { throw 'Invalid documentation' }
            return
        }
        if ($data) { return ($data | ConvertFrom-Json) }
    } catch {
        $reason = if ($_.Exception.Message -like 'HTTP *, expected *') { $_.Exception.Message } else { 'Request or response error' }
        throw "$verb $Path failed. $reason"
    } finally {
        if ($res) { $res.Dispose() }
        $req.Dispose()
    }
}

function Wait-TomatoFrame {
    param([string]$Event,[string]$Status)
    $clock = [Diagnostics.Stopwatch]::StartNew()
    $kind = ''
    $version = ''
    while ($clock.Elapsed.TotalSeconds -lt 23) {
        $read = $reader.ReadLineAsync()
        if (!$read.Wait(23000 - [int]$clock.ElapsedMilliseconds)) { break }
        $line = $read.Result
        if ($null -eq $line) { break }
        if ($line -eq ': heartbeat' -and $Event -eq 'heartbeat') { return }
        if (!$line) { $kind = ''; $version = '' }
        if ($line -match '^id: (\d+)$') { $version = $Matches[1] }
        if ($line -match '^event: (\w+)$') { $kind = $Matches[1] }
        if ($kind -eq $Event -and $line.StartsWith('data: ')) {
            $frame = $line.Substring(6) | ConvertFrom-Json
            if (!$Status -or $frame.status -eq $Status) { return $version }
        }
    }
    throw "Missing SSE event $Event $Status"
}

try {
    if ((Invoke-TomatoRequest '/livez').status -ne 'ok') { throw 'Liveness' }
    if ((Invoke-TomatoRequest '/readyz').status -ne 'ready') { throw 'Readiness' }
    Invoke-TomatoRequest '/docs' -Html
    $spec = Invoke-TomatoRequest '/openapi.json'
    foreach ($route in @('post /api/orders','get /api/orders/{id}','post /api/orders/{id}/status',
        'post /api/payments/webhook','post /api/riders/{id}/location','get /api/riders/{id}/offers',
        'post /api/riders/{id}/offers/{offerId}/accept','get /api/orders/{id}/track','post /api/support/ask')) {
        $method,$path = $route.Split(' ')
        if (!$spec.paths.$path.$method) { throw "Missing $route" }
    }
    if ([bool]$spec.paths.'/api/eval/actors'.post -ne $Assessment.IsPresent) { throw 'Unexpected evaluator configuration' }
    Write-Output 'Health, documentation and OpenAPI paths OK'
    if (!$Assessment) { return }
    if (!$env:PAYMENT_WEBHOOK_SECRET) { throw 'Set PAYMENT_WEBHOOK_SECRET privately' }

    $point = @{lat=12.97; lng=77.59}
    $actors = Invoke-TomatoRequest '/api/eval/actors' -Body @{customers=1;restaurants=1;riders=1;near=$point;rider_capacity=2}
    $customer = $actors.customers[0].token
    $restaurant = $actors.restaurants[0]
    $rider = $actors.riders[0]
    if (!$customer -or !$restaurant.token -or !$rider.token -or $rider.capacity -ne 2) { throw 'Actor fixture' }
    $items = @{restaurant_id=$restaurant.id; total=100; dropoff=@{lat=12.98;lng=77.60}}
    $key = @{'Idempotency-Key'=[guid]::NewGuid().ToString()}
    $order = Invoke-TomatoRequest '/api/orders' $customer $items $key 201
    $retry = Invoke-TomatoRequest '/api/orders' $customer $items $key 201
    $url = "/api/orders/$($order.id)"
    Invoke-TomatoRequest $url -Expected 401
    $view = Invoke-TomatoRequest $url $customer
    if (!$order.id -or $retry.id -ne $order.id -or $view.status -ne 'PLACED' -or $view.total -ne 100) { throw 'Order read or retry' }

    $payment = @{id=[guid]::NewGuid().ToString();type='payment.succeeded';data=@{order_id=$order.id;amount=100}} | ConvertTo-Json -Compress
    $stamp = [DateTimeOffset]::UtcNow.ToUnixTimeSeconds()
    $mac = [Security.Cryptography.HMACSHA256]::new($utf8.GetBytes($env:PAYMENT_WEBHOOK_SECRET))
    try { $hex = [BitConverter]::ToString($mac.ComputeHash($utf8.GetBytes("$stamp.$payment"))).Replace('-','').ToLowerInvariant() }
    finally { $mac.Dispose() }
    $signature = @{'X-Signature'="t=$stamp,v1=$hex"}
    $hook = '/api/payments/webhook'
    Invoke-TomatoRequest $hook -Body "$payment " -Headers $signature -Expected 401
    $null = Invoke-TomatoRequest $hook -Body $payment -Headers $signature
    Invoke-TomatoRequest $hook -Body $payment -Headers $signature -Expected 409
    $fleet = "/api/riders/$($rider.id)"
    Invoke-TomatoRequest "$fleet/location" $rider.token $point -Expected 204
    foreach ($stage in 'ACCEPTED','READY') {
        if ((Invoke-TomatoRequest "$url/status" $restaurant.token @{status=$stage}).status -ne $stage) { throw $stage }
    }
    $deadline = [DateTime]::UtcNow.AddSeconds(20)
    do {
        Start-Sleep -Milliseconds 500
        $offers = (Invoke-TomatoRequest "$fleet/offers" $rider.token).offers
        $selected = @($offers | Where-Object order_id -eq $order.id)
    } until ($selected.Count -or [DateTime]::UtcNow -gt $deadline)
    if ($selected.Count -ne 1 -or !$selected[0].offer_id) { throw 'Expected one offer in an isolated environment' }
    $accepted = Invoke-TomatoRequest "$fleet/offers/$($selected[0].offer_id)/accept" $rider.token -Post
    if ($accepted.id -ne $order.id -or $accepted.status -ne 'READY') { throw 'Assignment' }
    Write-Output 'Actors, authentication, order retry, payment integrity and dispatch OK'
    foreach ($q in 'Where is my order?','Why is it late?') {
        $reply = Invoke-TomatoRequest '/api/support/ask' $customer @{order_id=$order.id;question=$q}
        if ($reply.order_id -ne $order.id -or $reply.status -ne 'READY' -or $reply.answer -notmatch 'A rider is assigned') { throw 'Support response' }
    }
    Write-Output 'Grounded support shape OK. Check server counters separately for provider use.'
    $stream = Invoke-TomatoRequest "$url/track" $customer -Stream
    try {
        $reader = [IO.StreamReader]::new($stream.Content.ReadAsStreamAsync().GetAwaiter().GetResult())
        $cursor = Wait-TomatoFrame snapshot READY
        if (!$cursor) { throw 'Missing durable ID' }
        Invoke-TomatoRequest "$fleet/location" $rider.token @{lat=12.971;lng=77.591} -Expected 204
        $null = Wait-TomatoFrame location
        Wait-TomatoFrame heartbeat
        foreach ($stage in 'PICKED_UP','DELIVERED') {
            if ((Invoke-TomatoRequest "$url/status" $rider.token @{status=$stage}).status -ne $stage) { throw $stage }
            $null = Wait-TomatoFrame order $stage
        }
    } finally { $stream.Dispose() }
    $stream = Invoke-TomatoRequest "$url/track" $customer -Stream -Headers @{'Last-Event-ID'=$cursor}
    try {
        $reader = [IO.StreamReader]::new($stream.Content.ReadAsStreamAsync().GetAwaiter().GetResult())
        $null = Wait-TomatoFrame order PICKED_UP
        $null = Wait-TomatoFrame order DELIVERED
        $null = Wait-TomatoFrame snapshot DELIVERED
    } finally { $stream.Dispose() }
    Write-Output 'SSE snapshot, movement, heartbeat, delivery and replay OK'
    # Invalid order IDs exercise the authenticated budget without calling an AI provider.
    for ($i = 0; $i -lt 8; $i++) {
        if (Invoke-TomatoRequest '/api/support/ask' $customer '{}' -Expected 400 -ProbeLimit) {
            Write-Output 'Rate limiting and Retry-After OK'
            return
        }
    }
    throw 'Expected HTTP 429 under the assessment support budget'
} finally { $client.Dispose() }
