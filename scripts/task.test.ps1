# Exercise the real check-schema dispatcher with simulated psql and Go commands.
$ErrorActionPreference = 'Stop'
$LASTEXITCODE = 0
$taskScript = Join-Path $PSScriptRoot 'task.ps1'
$fixture = Join-Path ([IO.Path]::GetTempPath()) ("schema-test-" + [Guid]::NewGuid().ToString('N'))
$calls = [Collections.Generic.List[string]]::new()
$migrationTargets = [Collections.Generic.List[string]]::new()
$auditTargets = [Collections.Generic.List[string]]::new()

function go {
    $db = ([Uri]$env:ONES_DATABASE_URL).AbsolutePath
    if ($db -notmatch '^/ones_schema_([ab])_[0-9a-f]+$') { throw "Unexpected database: $db" }
    if ($args[-1] -eq 'migrate') { $migrationTargets.Add($db) }
    $calls.Add("$($Matches[1]) $args")
}

function psql {
    $sql = $input -join "`n"
    if ($sql -match 'audit_ledger') {
        $auditTargets.Add(([Uri]$args[-1]).AbsolutePath)
        if ($auditTargets.Count -eq $driftAt) { return '{}' }
        return ($audit | ConvertTo-Json -Depth 5 -Compress)
    }
    if ($sql -match 'pg_get_functiondef') { return 'public_tables=232', 'public_functions=62' }
}

function Invoke-CheckFixture([string]$ExpectedError = '', [int]$DriftAt = 0) {
    $calls.Clear()
    $migrationTargets.Clear()
    $auditTargets.Clear()
    $rejected = $false
    try {
        & $taskScript -Task check-schema -DatabaseUrl 'postgres://localhost/postgres' -BackendDir $fixture @options | Out-Null
    } catch {
        if (-not $ExpectedError -or -not $_.Exception.Message.Contains($ExpectedError)) { throw }
        $rejected = $true
    }
    $firstDb = $migrationTargets[0]
    if ($firstDb -cnotmatch '^/ones_schema_a_([0-9a-f]+)$') { throw "Unexpected first migration target: $firstDb" }
    $targets = "$firstDb,/ones_schema_b_$($Matches[1]),$firstDb"
    if (($migrationTargets -join ',') -cne $targets) { throw "Unexpected migration targets: $migrationTargets" }
    if (($auditTargets -join ',') -cne $targets) { throw "Unexpected audit targets: $auditTargets" }
    if ($ExpectedError) {
        if (-not $rejected) { throw "Expected rejection: $ExpectedError" }
        return
    }
    $expected = @('a', 'b', 'a') | ForEach-Object { "$_ run -mod=readonly $entry migrate" }
    if ($entry -eq './cmd/server') { $expected += 'a run -mod=readonly ./cmd/server search-reindex' }
    if (($calls -join ',') -cne ($expected -join ',')) { throw "Unexpected command sequence: $calls" }
}

try {
    foreach ($entry in './cmd/server', './cmd/sample') {
        $directory = 'internal/data/schema/migrations'
        $sql = "CREATE TABLE items(id text PRIMARY KEY);`n"
        $options = @{}
        if ($entry -eq './cmd/sample') {
            $directory = 'internal/data/schema/sample/migrations'
            $template = Join-Path $PSScriptRoot '../internal/data/schema/template/0001_infra.sql'
            $sql = ([IO.File]::ReadAllText($template) -replace "`r`n", "`n") + $sql
            $options = @{ MigrationEntry = $entry; MigrationDirectory = $directory }
        }
        $path = Join-Path $fixture $directory
        $null = [IO.Directory]::CreateDirectory($path)
        $name = '0001_baseline.sql'
        $file = Join-Path $path $name
        [IO.File]::WriteAllText($file, $sql)
        $row = @{ name = $name; checksum = (Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash.ToLowerInvariant() }
        [IO.File]::WriteAllText($file, ($sql -replace "`n", "`r`n"))
        $audit = @{ schemaExists = $true; tables = @(1..232); routines = @(1..62); views = @(); ledger = @($row) }
        Invoke-CheckFixture
        Invoke-CheckFixture 'fingerprint mismatch' -DriftAt 2
        Invoke-CheckFixture 'fingerprint drifted' -DriftAt 3
        $audit.ledger = @()
        Invoke-CheckFixture 'exactly one'
        $audit.ledger = @($row, $row)
        Invoke-CheckFixture 'exactly one'
        $audit.ledger = @($row)
        $row.name = 'wrong.sql'
        Invoke-CheckFixture 'checksum mismatch'
        $row.name = $name
        $row.extra = 'unexpected'
        Invoke-CheckFixture 'checksum mismatch'
        $row.Remove('extra')
        $row.checksum = 'invalid'
        Invoke-CheckFixture 'checksum mismatch'
        [IO.File]::WriteAllText((Join-Path $path 'extra.sql'), 'SELECT 1;')
        Invoke-CheckFixture 'exactly one'
    }
    Write-Output 'Shared and independent baseline ledger tests passed.'
} finally {
    if ([IO.Directory]::Exists($fixture)) { [IO.Directory]::Delete($fixture, $true) }
}
