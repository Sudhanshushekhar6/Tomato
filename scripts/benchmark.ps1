# Run from the repository root in a new PowerShell process. No shared stores.
param([ValidateSet('A','B','Burst','Contention','Fault')][string]$Profile='B',
      [int]$Seed=42, [switch]$Batching, [switch]$Surge, [switch]$LongPickup, [switch]$PacedPolling)
$ErrorActionPreference='Stop'
$env:POSTGRES_PASSWORD=[guid]::NewGuid().ToString('N')
$env:REDIS_PASSWORD=[guid]::NewGuid().ToString('N')
$env:JWT_SECRET=[guid]::NewGuid().ToString('N')
$env:PAYMENT_WEBHOOK_SECRET=((Get-Content REQUIREMENTS.md | Where-Object {$_ -match '^whsec'}) -replace '\\','').Trim()
$env:EVAL_ENABLED='true'
$env:LLM_PROVIDER='disabled'

$env:HTTP_PORT="0"
$env:RATE_LIMIT_ENABLED="true"
$env:BATCHING_ENABLED=$Batching.IsPresent.ToString().ToLowerInvariant()
$env:SURGE_ENABLED=$Surge.IsPresent.ToString().ToLowerInvariant()
$failedRuns=0
New-Item -ItemType Directory -Path bin/results -Force | Out-Null
docker info --format 'Docker {{.ServerVersion}} CPUs {{.NCPU}} RAM {{.MemTotal}} OS {{.OperatingSystem}}'
Write-Output "$env:PROCESSOR_IDENTIFIER CPUs $env:NUMBER_OF_PROCESSORS"

if($LASTEXITCODE){throw 'Docker engine unavailable'}
go build -o bin/simulator.exe ./cmd/simulator
if($LASTEXITCODE){throw 'simulator build failed'}
$name="$Profile-$Seed-$([guid]::NewGuid().ToString('N').Substring(0,10))"
$options=switch($Profile){
 'A' {'-orders 200 -duration 10s'}
 'Burst' {'-orders 300 -duration 15s -burst'}
 'Fault' {'-orders 20 -duration 10s -riders 20 -accept 0.8 -offline 0.1 -duplicate -drain 120s'}
 default {'-orders 300 -duration 120s'}
}
$options+=" -seed $Seed"
if($PacedPolling){$options+=" -pickup 2500ms -poll 1s"}
elseif($LongPickup){$options+=" -pickup 2s"}
$project='tomato-bench-'+[guid]::NewGuid().ToString('N').Substring(0,10)
$overlay='services:
 postgres:
   ports: ["127.0.0.1::5432"]
 app:
   build: .
 migrate:
   build: .'
$file="bin/results/$name.json"
if(Test-Path $file){throw 'duplicate run name'}
try {
    $overlay | docker compose -p $project -f compose.yaml -f - up --build -d --wait
    if($LASTEXITCODE){throw 'failed startup'}
    $base="http://$(docker compose -p $project port app 8080)"
    $pg=docker compose -p $project port postgres 5432
    $env:SIM_DATABASE_URL="postgres://tomato:$($env:POSTGRES_PASSWORD)@$pg/tomato?sslmode=disable"
    $argsList=$options -split ' '
    $stress=$null
    if($Profile -eq 'Contention'){
        $stress=Start-Process -FilePath (Get-Command go).Source -ArgumentList 'build','-a','-p','2','-o','bin/contention.exe','./cmd/simulator' -WindowStyle Hidden -PassThru
    }
    Write-Output "START $name"
    & .\bin\simulator.exe -base $base -out $file @argsList
    $rc=$LASTEXITCODE
    if($rc){$failedRuns++}
    $summary=Get-Content $file -Raw | ConvertFrom-Json
    $stats=@(docker compose -p $project logs --no-log-prefix app | Where-Object {$_ -match '"msg":"(tracking totals|rider presence totals|dispatch totals|runtime sample)"'} | ForEach-Object {$_|ConvertFrom-Json})
    $m=@{}
    foreach($k in 'pool_max','pool_busy','pool_size','pool_waits','wait_ms','goroutines','heap_bytes','queue_lag','pending','slow','redis_us','redis_calls','conflicts','search_retries','publish_errors','worker_errors'){
        $m[$k]=($stats | Where-Object {$null -ne $_.$k} | Measure-Object -Property $k -Maximum).Maximum
    }
    $m['cpu']=docker compose -p $project exec -T app cat /sys/fs/cgroup/cpu.stat | Select-String '^usage_usec ' | ForEach-Object { $_.Line.Split(' ')[1] }
    $m['memory_peak']=docker compose -p $project exec -T app cat /sys/fs/cgroup/memory.peak
    $m['routes']=[int](docker compose -p $project exec -T postgres psql -U tomato -Atc 'SELECT count(*) FROM routes')
    if($LASTEXITCODE){throw 'route count'}
    $m['batching']=$env:BATCHING_ENABLED
    $m['surge']=$env:SURGE_ENABLED
    if($stress){$m['buildRunningAtDrain']=!$stress.HasExited;$stress.WaitForExit();$m['buildExit']=$stress.ExitCode}
    $summary|Add-Member -NotePropertyName Server -NotePropertyValue $m
    $summary|ConvertTo-Json -Depth 6|Set-Content -Encoding ascii $file
    Write-Output "DONE $name rc=$rc $(($summary.Errors|ConvertTo-Json -Compress))"
    if($Profile -eq 'A') {
        docker compose -p $project exec -T postgres psql -U tomato -Atc "EXPLAIN ANALYZE SELECT id FROM outbox WHERE consumed_at IS NULL AND dead_at IS NULL AND next_publish_at<=now() ORDER BY next_publish_at,id LIMIT 32; EXPLAIN ANALYZE SELECT id FROM offers WHERE state='PENDING' AND expires_at<=now(); EXPLAIN ANALYZE SELECT id FROM orders WHERE status='READY' ORDER BY status_since LIMIT 64;"
    }
}finally{docker compose -p $project down -v}
exit $failedRuns
