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
    if ($sql -match 'pg_get_functiondef') { return 'public_tables=179', 'public_functions=62' }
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
    foreach ($first in '0001_baseline.sql', '0001_infra.sql', '0001_infra_v2.sql') {
        $entry = './cmd/server'
        $directory = 'internal/data/schema/migrations'
        $options = @{}
        if ($first -ne '0001_baseline.sql') {
            $entry = './cmd/sample'
            $directory = "sample-$first/migrations"
            $options = @{ MigrationEntry = $entry; MigrationDirectory = $directory; MigrationFirstFile = $first }
        }
        $path = Join-Path $fixture $directory
        $null = [IO.Directory]::CreateDirectory($path)
        $audit = @{ schemaExists = $true; tables = @(1..179); routines = @(1..62); views = @(); ledger = @() }
        foreach ($name in $first, '0002_domain_baseline.sql') {
            $file = Join-Path $path $name
            [IO.File]::WriteAllText($file, "-- $name`n")
            $row = @{ name = $name; checksum = (Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash.ToLowerInvariant() }
            $audit.ledger += $row
            if ($audit.ledger.Count -eq 1) {
                if ($first -eq '0001_baseline.sql') { Invoke-CheckFixture }
                else { Invoke-CheckFixture 'Invalid migration version' }
            }
            $row.version = $audit.ledger.Count
            $row.state = 'applied'
            $row.min_compatible_version = 1
            Invoke-CheckFixture
        }
        Invoke-CheckFixture 'fingerprint mismatch' -DriftAt 2
        Invoke-CheckFixture 'fingerprint drifted' -DriftAt 3
        $row.state = 'applying'
        Invoke-CheckFixture 'Invalid migration version'
        $row.state = 'applied'
        $row.checksum = 'invalid'
        Invoke-CheckFixture 'checksum mismatch'
        $options.MigrationFirstFile = if ($first -eq '0001_infra.sql') { '0001_infra_v2.sql' } else { '0001_infra.sql' }
        Invoke-CheckFixture 'complete migration chain'
    }
    Write-Output 'Shared and independent migration ledger tests passed.'
} finally {
    if ([IO.Directory]::Exists($fixture)) { [IO.Directory]::Delete($fixture, $true) }
}
