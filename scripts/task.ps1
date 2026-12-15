param(
    [Parameter(Mandatory = $true)]
    [ValidateSet(
        'fmt',
        'fmt-check',
        'vet',
        'lint',
        'lint-all',
        'docs-check',
        'check-contracts',
        'check-schema',
        'check-arch',
        'test-unit',
        'test-pkg',
        'test-all',
        'bench-fast',
        'docker-build'
    )]
    [string]$Task,

    [string]$BackendDir = '.',
    [string]$DatabaseUrl = '',
    [string]$MigrationEntry = './cmd/server',
    [string]$MigrationDirectory = 'internal/data/schema/migrations',
    [ValidateSet('0001_baseline.sql', '0001_infra.sql', '0001_infra_v2.sql')]
    [string]$MigrationFirstFile = '0001_baseline.sql',
    [string]$Pkg = './internal/biz/authz',
    [string]$Run = '',
    [string[]]$AllowedSkips = @(
        'github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture/TestWebhookArchiveRecoveryFixture',
        'github.com/AsterLabsHQ/aster-server/internal/server/TestGlobalSearchRoughPerformanceOnPostgres',
        'github.com/AsterLabsHQ/aster-server/internal/server/TestGlobalSearchUnauthorizedIsolationAndPinyinOnPostgres',
        'github.com/AsterLabsHQ/aster-server/internal/server/TestSearchWriteCostOnPostgres',
        'github.com/AsterLabsHQ/aster-server/internal/server/TestSearchUpdateWriteCostOnPostgres'
    ),
    [string[]]$RequiredTests = @(),
    [string]$ImageTag = 'ones-backend:local',
    [ValidateSet('', 'schema', 'schema-once', 'template-wal', 'template-filecopy')]
    [string]$TestDbMode = '',
    [switch]$NoLock,
    [switch]$StrictArch,
    [switch]$SkipGuard,
    [switch]$NoEphemeralDb,
    [switch]$StrictLF,
    [switch]$VerifyDocTargets
)

$ErrorActionPreference = 'Stop'
$RepoRoot = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '..')).Path
$BackendPath = if ([IO.Path]::IsPathRooted($BackendDir)) {
    (Resolve-Path -LiteralPath $BackendDir).Path
} else {
    (Resolve-Path -LiteralPath (Join-Path $RepoRoot $BackendDir)).Path
}

function Test-IsWindowsHost {
    # Compatible with both Windows PowerShell 5.1 and PowerShell 7+ even when $env:OS is unset.
    return ([Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT)
}

function Assert-LastExitCode([string]$Context) {
    if ($LASTEXITCODE -ne 0) {
        throw "$Context failed with exit code $LASTEXITCODE"
    }
}

function Resolve-ToolchainGofmt {
    $goroot = (& go env GOROOT).Trim()
    Assert-LastExitCode 'go env GOROOT'
    $exeName = if (Test-IsWindowsHost) { 'gofmt.exe' } else { 'gofmt' }
    $candidate = Join-Path (Join-Path $goroot 'bin') $exeName
    if (-not (Test-Path -LiteralPath $candidate -PathType Leaf)) {
        throw "Active Go toolchain gofmt not found at $candidate"
    }
    return $candidate
}

function Get-StringSha256([string]$Text) {
    $bytes = [Text.Encoding]::UTF8.GetBytes($Text)
    $sha = [Security.Cryptography.SHA256]::Create()
    try {
        return ([BitConverter]::ToString($sha.ComputeHash($bytes)) -replace '-', '').ToLowerInvariant()
    } finally {
        $sha.Dispose()
    }
}

function Invoke-WithRegressionLock([string]$Label, [scriptblock]$Body) {
    if ($NoLock) {
        & $Body
        return
    }
    $lockPath = Join-Path $RepoRoot '.regress.lock'
    $ownerFile = Join-Path $lockPath 'owner.txt'
    $observed = $null
    while ($true) {
        try {
            $null = New-Item -ItemType Directory -Path $lockPath -ErrorAction Stop
            break
        } catch {
            if (-not (Test-Path -LiteralPath $lockPath -PathType Container)) { throw }
            $current = Get-Content -LiteralPath $ownerFile -Raw -ErrorAction SilentlyContinue
            if ([string]::IsNullOrWhiteSpace($current)) { $current = 'owner marker unavailable' }
            $current = $current.Trim()
            if ($observed -ne $current) {
                Write-Output "Waiting for .regress.lock held by: $current"
                $observed = $current
            }
            Start-Sleep -Seconds 10
        }
    }
    $owner = "task $Label $(Get-Date -Format 'yyyy-MM-dd HH:mm:ss.fff K')"
    try {
        [IO.File]::WriteAllText($ownerFile, $owner, [Text.UTF8Encoding]::new($false))
        Write-Output "Acquired .regress.lock ($owner)"
        & $Body
    } finally {
        if ((Test-Path -LiteralPath $ownerFile -PathType Leaf) -and ([IO.File]::ReadAllText($ownerFile) -eq $owner)) {
            [IO.File]::Delete($ownerFile)
            [IO.Directory]::Delete($lockPath)
            Write-Output 'Released .regress.lock'
        } else {
            Write-Warning '.regress.lock owner marker changed; refusing to force-delete lock'
        }
    }
}

function Start-EphemeralPostgres([string]$Prefix) {
    $runId = [Guid]::NewGuid().ToString('N').Substring(0, 10)
    $container = "$Prefix-$runId"
    $password = [Guid]::NewGuid().ToString('N')
    $dbName = "ones_ephemeral_$runId"
    $image = 'postgres:17-alpine'

    $null = docker image inspect $image 2>$null
    $pullFlag = if ($LASTEXITCODE -eq 0) { '--pull=never' } else { '--pull=missing' }

    $null = docker run -d --rm $pullFlag --name $container --publish '127.0.0.1::5432' `
        --tmpfs '/var/lib/postgresql/data:rw,size=805306368' `
        -e 'POSTGRES_INITDB_ARGS=--locale=en_US.utf8' `
        -e 'POSTGRES_USER=ones' `
        -e "POSTGRES_PASSWORD=$password" `
        -e "POSTGRES_DB=$dbName" `
        $image -c 'max_wal_size=192MB' -c 'shared_buffers=96MB'
    Assert-LastExitCode 'docker run ephemeral postgres:17-alpine'

    $ready = $false
    for ($i = 0; $i -lt 80; $i++) {
        docker exec $container pg_isready -q -h 127.0.0.1 -U ones -d $dbName 2>$null
        if ($LASTEXITCODE -eq 0) { $ready = $true; break }
        Start-Sleep -Milliseconds 250
    }
    if (-not $ready) {
        docker stop $container 2>$null | Out-Null
        throw "Ephemeral PostgreSQL container $container did not become ready"
    }

    $binding = (docker port $container '5432/tcp' | Select-Object -First 1)
    if ($binding -notmatch '^127\.0\.0\.1:(\d+)$') {
        docker stop $container 2>$null | Out-Null
        throw "Unexpected container port binding: $binding"
    }
    $port = $Matches[1]
    return [PSCustomObject]@{
        Container = $container
        Port      = $port
        User      = 'ones'
        Password  = $password
        Database  = $dbName
        Dsn       = "postgres://ones:$password@127.0.0.1:$port/${dbName}?sslmode=disable"
    }
}

function Stop-EphemeralPostgres($Pg) {
    if ($null -ne $Pg -and $Pg.Container) {
        docker stop $Pg.Container 2>$null | Out-Null
        Write-Output "Stopped ephemeral PostgreSQL container $($Pg.Container)"
    }
}

function Invoke-Psql([object]$Pg, [string]$ExternalDsn, [string]$Database, [string]$SqlText, [string[]]$ExtraArgs = @()) {
    if ($null -ne $Pg) {
        $argsList = @('exec', '-i', $Pg.Container, 'psql', '-X', '-v', 'ON_ERROR_STOP=1', '-U', $Pg.User, '-d', $Database) + $ExtraArgs
        $output = $SqlText | & docker @argsList
        Assert-LastExitCode "docker exec psql ($Database)"
        return $output
    }
    $uri = [Uri]$ExternalDsn
    $targetDsn = $ExternalDsn
    if ($Database) {
        $builder = [UriBuilder]::new($uri)
        $builder.Path = "/$Database"
        $targetDsn = $builder.Uri.AbsoluteUri
    }
    $argsList = @('-X', '-v', 'ON_ERROR_STOP=1') + $ExtraArgs + @($targetDsn)
    $output = $SqlText | & psql @argsList
    Assert-LastExitCode "psql ($Database)"
    return $output
}

function Invoke-GoTestJson(
    [string[]]$Packages,
    [string[]]$ExtraArgs,
    [bool]$EnforceSkipGuard,
    [string[]]$ReqTests = @(),
    [string[]]$AllowList = $AllowedSkips
) {
    # Resolve package patterns into canonical Go import paths so every expected package
    # must report a terminal state (pass / fail / no-test-files).
    $expectedPkgs = @(& go list -mod=readonly @Packages)
    Assert-LastExitCode "go list $($Packages -join ' ')"
    if ($expectedPkgs.Count -eq 0) {
        throw "No Go packages matched: $($Packages -join ', ')"
    }

    $allowSet = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
    foreach ($entry in $AllowList) {
        if (-not [string]::IsNullOrWhiteSpace($entry)) {
            $null = $allowSet.Add($entry.Trim())
        }
    }

    $completedTop = @{}
    $skippedExact = @{}
    $passedExact = [Collections.Generic.HashSet[string]]::new([StringComparer]::Ordinal)
    $failedTests = [Collections.Generic.List[string]]::new()
    $unexpectedSkips = [Collections.Generic.List[string]]::new()
    $pkgTerminal = @{}
    $pkgNoTestFiles = @{}
    $captured = @{}
    $state = @{
        BuildFailed    = $false
        PanicOrTimeout = $false
    }

    $goArgs = @('test', '-mod=readonly', '-count=1', '-json') + $ExtraArgs + $Packages
    $prevPref = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    $testExit = 0
    try {
        & go @goArgs 2>&1 | ForEach-Object {
            $line = "$_"
            try {
                $ev = ConvertFrom-Json -InputObject $line -ErrorAction Stop
            } catch {
                Write-Output $line
                if ($line -match 'panic:|test timed out after|build failed|\[build failed\]') {
                    $state.PanicOrTimeout = $true
                }
                return
            }
            $pkgName = $ev.Package
            $act = $ev.Action

            if ($act -eq 'build-output') {
                Write-Output $ev.Output.TrimEnd()
                return
            }
            if ($act -eq 'build-fail') {
                $state.BuildFailed = $true
                Write-Output "BUILD FAILED: $($ev.ImportPath)"
                return
            }

            if ($act -eq 'output') {
                $outText = $ev.Output
                if ($ev.Test) {
                    $key = "$pkgName/$($ev.Test)"
                    if (-not $captured.ContainsKey($key)) {
                        $captured[$key] = [Collections.Generic.List[string]]::new()
                    }
                    $captured[$key].Add($outText.TrimEnd())
                } elseif ($pkgName -and $outText -match '\[no test files\]') {
                    $pkgNoTestFiles[$pkgName] = $true
                }
                if ($outText -match 'panic:|test timed out after') {
                    $state.PanicOrTimeout = $true
                    Write-Output $outText.TrimEnd()
                } elseif (-not $ev.Test -and $outText -match 'FAIL|build failed|E4_PROFILE_JSON=|E4_HARNESS_CLEANUP_ERROR') {
                    Write-Output $outText.TrimEnd()
                }
                return
            }

            if ($act -in @('pass', 'fail', 'skip') -and $ev.Test) {
                $fullKey = "$pkgName/$($ev.Test)"
                if ($act -eq 'pass') {
                    $null = $passedExact.Add($fullKey)
                } elseif ($act -eq 'fail') {
                    $failedTests.Add($fullKey)
                    Write-Output "FAILED $fullKey"
                    if ($captured.ContainsKey($fullKey)) {
                        $captured[$fullKey] | ForEach-Object { Write-Output "  $_" }
                    }
                } elseif ($act -eq 'skip') {
                    # Evaluate EVERY skipped test AND subtest (paths containing '/') against the exact package/test allowlist.
                    $skippedExact[$pkgName] = [int]$skippedExact[$pkgName] + 1
                    $isAllowed = $allowSet.Contains($fullKey)
                    if ($EnforceSkipGuard -and -not $isAllowed) {
                        $unexpectedSkips.Add($fullKey)
                        Write-Output "UNEXPECTED SKIP: $fullKey"
                        if ($captured.ContainsKey($fullKey)) {
                            $captured[$fullKey] | ForEach-Object { Write-Output "  $_" }
                        }
                    } else {
                        Write-Output "Allowed skip: $fullKey"
                    }
                }
                if ($ev.Test -notmatch '/') {
                    $completedTop[$pkgName] = [int]$completedTop[$pkgName] + 1
                    if ($completedTop[$pkgName] % 50 -eq 0) {
                        Write-Output "$pkgName completed $($completedTop[$pkgName]) top-level tests"
                    }
                }
                $captured.Remove($fullKey) | Out-Null
                return
            }

            if ($act -in @('pass', 'fail', 'skip') -and $pkgName) {
                if ($act -eq 'skip' -and $pkgNoTestFiles[$pkgName]) {
                    $pkgTerminal[$pkgName] = 'no-test-files'
                    Write-Output "NO_TEST_FILES $pkgName"
                } else {
                    $pkgTerminal[$pkgName] = $act
                    if ($act -eq 'skip' -and $EnforceSkipGuard) {
                        $unexpectedSkips.Add("$pkgName [package-level skip]")
                        Write-Output "UNEXPECTED PACKAGE SKIP: $pkgName"
                    } else {
                        Write-Output "$($act.ToUpper()) $pkgName ($($ev.Elapsed)s, $([int]$completedTop[$pkgName]) top-level tests, $([int]$skippedExact[$pkgName]) skipped)"
                    }
                }
            }
        }
        $testExit = $LASTEXITCODE
    } finally {
        $ErrorActionPreference = $prevPref
    }

    $problems = [Collections.Generic.List[string]]::new()
    if ($testExit -ne 0) {
        $problems.Add("go test exited with code $testExit")
    }
    if ($state.BuildFailed) {
        $problems.Add('Go compilation failed (build-fail)')
    }
    if ($state.PanicOrTimeout) {
        $problems.Add('Go test emitted panic or timeout')
    }
    if ($failedTests.Count -gt 0) {
        $problems.Add("failed tests ($($failedTests.Count)): $($failedTests -join ', ')")
    }

    $missingPkgs = [Collections.Generic.List[string]]::new()
    foreach ($ep in $expectedPkgs) {
        if (-not $pkgTerminal.ContainsKey($ep)) {
            $missingPkgs.Add($ep)
        } elseif ($pkgTerminal[$ep] -eq 'fail') {
            $problems.Add("package failed: $ep")
        }
    }
    if ($missingPkgs.Count -gt 0) {
        $problems.Add("expected package(s) missing terminal outcome: $($missingPkgs -join ', ')")
    }

    if ($EnforceSkipGuard -and $unexpectedSkips.Count -gt 0) {
        $problems.Add("skip guard failed ($($unexpectedSkips.Count) unexpected skip(s)): $($unexpectedSkips -join ', ')")
    }

    $missingReq = [Collections.Generic.List[string]]::new()
    foreach ($req in $ReqTests) {
        if (-not [string]::IsNullOrWhiteSpace($req) -and -not $passedExact.Contains($req.Trim())) {
            $missingReq.Add($req.Trim())
        }
    }
    if ($missingReq.Count -gt 0) {
        $problems.Add("required test(s) did not execute and pass: $($missingReq -join ', ')")
    }

    if ($problems.Count -gt 0) {
        throw ($problems -join '; ')
    }
}

function Invoke-Staticcheck([string]$Checks) {
    Push-Location $BackendPath
    try {
        $toolsMod = Join-Path $BackendPath 'tools.mod'
        if (-not (Test-Path -LiteralPath $toolsMod -PathType Leaf)) {
            throw "Missing $toolsMod; pinned staticcheck tool module is required (do not use .dev-worktrees binaries)"
        }
        $ver = & go tool '-modfile=tools.mod' staticcheck -version
        Assert-LastExitCode 'go tool -modfile=tools.mod staticcheck -version'
        Write-Output "Running pinned staticcheck ($ver) with -checks $Checks"
        & go tool '-modfile=tools.mod' staticcheck -checks $Checks ./...
        Assert-LastExitCode "staticcheck -checks $Checks"
    } finally {
        Pop-Location
    }
}

function Assert-PostgresNoResidualTestResources([object]$Pg, [string]$ExternalDsn, [string]$BaseDb) {
    $dbs = @(Invoke-Psql $Pg $ExternalDsn $BaseDb "SELECT datname FROM pg_database WHERE datname LIKE 'ones\_t\_%' ESCAPE '\' OR datname LIKE 'ones\_tpl\_%' ESCAPE '\' ORDER BY datname;" @('-Atq') | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
    $roles = @(Invoke-Psql $Pg $ExternalDsn $BaseDb "SELECT rolname FROM pg_roles WHERE rolname LIKE 'ones\_rt\_%' ESCAPE '\' OR rolname LIKE 'ones\_test\_%\_runtime%' ESCAPE '\' ORDER BY rolname;" @('-Atq') | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
    if ($dbs.Count -gt 0 -or $roles.Count -gt 0) {
        throw "Residual PostgreSQL test resources detected: databases=[$($dbs -join ', ')] roles=[$($roles -join ', ')]"
    }
    Write-Output 'PostgreSQL residual audit passed (0 leaked databases, 0 leaked roles).'
}

function Assert-MigrationLedger(
    [object]$Audit,
    [string]$Directory = (Join-Path $BackendPath 'internal/data/schema/migrations'),
    [string]$FirstFile = '0001_baseline.sql'
) {
    $files = @(Get-ChildItem -LiteralPath $Directory -File -Filter '*.sql' | Sort-Object Name)
    $rows = @($Audit.ledger)
    if (-not $Audit.schemaExists -or $files.Count -eq 0 -or $rows.Count -ne $files.Count -or
        $files[0].Name -cne $FirstFile) {
        throw "Schema audit expected the complete migration chain starting with $FirstFile in $Directory"
    }
    for ($i = 0; $i -lt $files.Count; $i++) {
        $file = $files[$i]
        $row = $rows[$i]
        $version = $i + 1
        $pattern = '^{0:D4}_[a-z0-9_]+\.sql$' -f $version
        $sql = [IO.File]::ReadAllText($file.FullName) -replace "`r`n", "`n"
        if ($file.Name -cnotmatch $pattern -or $row.name -cne $file.Name -or $row.checksum -cne (Get-StringSha256 $sql)) {
            throw "Migration name or checksum mismatch for $($file.Name)"
        }
        if ($FirstFile -ceq '0001_baseline.sql' -and $rows.Count -eq 1 -and
            $null -eq $row.version -and $null -eq $row.state -and $null -eq $row.min_compatible_version) {
            continue # Only the shared B2 ledger predates versioned migrations.
        }
        if ($row.version -ne $version -or $row.state -cne 'applied' -or $null -eq $row.min_compatible_version -or
            $row.min_compatible_version -lt 0 -or $row.min_compatible_version -gt $version) {
            throw "Invalid migration version, state or compatibility floor for $($file.Name)"
        }
    }
}

function Run-CheckSchema([string]$Entry, [string]$Directory, [string]$FirstFile) {
    $pg = $null
    $adminDsn = $DatabaseUrl
    $runId = [Guid]::NewGuid().ToString('N').Substring(0, 8)
    $dbA = "ones_schema_a_$runId"
    $dbB = "ones_schema_b_$runId"
    $runtimeRole = "ones_rt_$runId"
    $runtimePass = [Guid]::NewGuid().ToString('N')
    $prevDbUrl = $env:ONES_DATABASE_URL
    $mainError = $null
    $cleanupErrors = [Collections.Generic.List[string]]::new()

    try {
        if ([string]::IsNullOrWhiteSpace($adminDsn)) {
            $pg = Start-EphemeralPostgres 'ones-schema-check'
            $adminDsn = $pg.Dsn
        }

        $baseUri = [Uri]$adminDsn
        $baseDb = $baseUri.AbsolutePath.TrimStart('/')
        if ([string]::IsNullOrWhiteSpace($baseDb)) { $baseDb = 'postgres' }

        # Build isolated schema verification databases from template0.
        Invoke-Psql $pg $adminDsn $baseDb "CREATE DATABASE $dbA WITH TEMPLATE template0; CREATE DATABASE $dbB WITH TEMPLATE template0;" | Out-Null

        $dsnA = ([UriBuilder]::new($baseUri))
        $dsnA.Path = "/$dbA"
        $dsnAStr = $dsnA.Uri.AbsoluteUri

        $dsnB = ([UriBuilder]::new($baseUri))
        $dsnB.Path = "/$dbB"
        $dsnBStr = $dsnB.Uri.AbsoluteUri

        $auditSqlPath = Join-Path (Join-Path $RepoRoot 'scripts') 'audit-postgres-schema.sql'
        $auditSql = [IO.File]::ReadAllText($auditSqlPath)
        if (-not [IO.Path]::IsPathRooted($Directory)) {
            $Directory = Join-Path $BackendPath $Directory
        }

        Push-Location $BackendPath
        try {
            Write-Output "1/5 Loading baseline into empty template0 database A ($dbA)..."
            $env:ONES_DATABASE_URL = $dsnAStr
            & go run -mod=readonly $Entry migrate
            Assert-LastExitCode "migrate empty database A ($dbA)"
            $auditA1Raw = (Invoke-Psql $pg $adminDsn $dbA $auditSql) -join "`n"

            Write-Output "2/5 Loading baseline into empty template0 database B ($dbB) and verifying idempotent re-run on A..."
            $env:ONES_DATABASE_URL = $dsnBStr
            & go run -mod=readonly $Entry migrate
            Assert-LastExitCode "migrate empty database B ($dbB)"
            $auditB1Raw = (Invoke-Psql $pg $adminDsn $dbB $auditSql) -join "`n"

            $env:ONES_DATABASE_URL = $dsnAStr
            & go run -mod=readonly $Entry migrate
            Assert-LastExitCode "idempotent re-migrate on database A ($dbA)"
            $auditA2Raw = (Invoke-Psql $pg $adminDsn $dbA $auditSql) -join "`n"
        } finally {
            Pop-Location
        }

        $fpA1 = Get-StringSha256 $auditA1Raw
        $fpB1 = Get-StringSha256 $auditB1Raw
        $fpA2 = Get-StringSha256 $auditA2Raw
        if ($fpA1 -ne $fpB1) {
            throw "Schema catalog fingerprint mismatch between empty DB A ($fpA1) and empty DB B ($fpB1)"
        }
        if ($fpA1 -ne $fpA2) {
            throw "Schema catalog fingerprint drifted after idempotent re-migrate on DB A ($fpA1 -> $fpA2)"
        }
        $auditJson = ConvertFrom-Json -InputObject $auditA1Raw
        # The fingerprint includes every ledger field except applied_at.
        Assert-MigrationLedger $auditJson $Directory $FirstFile
        Write-Output "  Structural fingerprints identical across A1/B1/A2 ($($fpA1.Substring(0,16))) | migration chain verified"
        Write-Output "  Audit catalog counts: tables=$($auditJson.tables.Count), views=$($auditJson.views.Count), routines=$($auditJson.routines.Count)"

        # Steps 3-5 assume the shared catalog and CLI. The independent database
        # end-to-end fixture belongs to B3-4a, when cmd/sample is available.
        if ($FirstFile -ceq '0001_baseline.sql') {
            Invoke-SharedSchemaChecks $pg $adminDsn $dbA $auditJson $runtimeRole $runtimePass
        } else {
            Write-Output 'Independent database migration chain and structural fingerprints passed.'
        }
    } catch {
        $mainError = $_
    } finally {
        $env:ONES_DATABASE_URL = $prevDbUrl
        if ($null -ne $pg) {
            Stop-EphemeralPostgres $pg
        } elseif (-not [string]::IsNullOrWhiteSpace($adminDsn)) {
            $cleanup = @(
                @{ Label = "drop $dbA"; Sql = "DROP DATABASE IF EXISTS $dbA WITH (FORCE);" },
                @{ Label = "drop $dbB"; Sql = "DROP DATABASE IF EXISTS $dbB WITH (FORCE);" }
            )
            if ($FirstFile -ceq '0001_baseline.sql') {
                $cleanup += @{ Label = "drop $runtimeRole"; Sql = "DROP ROLE IF EXISTS $runtimeRole;" }
            }
            foreach ($stmt in $cleanup) {
                try {
                    Invoke-Psql $null $adminDsn $baseDb $stmt.Sql | Out-Null
                } catch {
                    $cleanupErrors.Add("$($stmt.Label): $_")
                }
            }
        }
    }

    if ($null -ne $mainError -and $cleanupErrors.Count -gt 0) {
        throw "$mainError; additionally cleanup failed: $($cleanupErrors -join ' | ')"
    }
    if ($null -ne $mainError) {
        throw $mainError
    }
    if ($cleanupErrors.Count -gt 0) {
        throw "Schema check cleanup failed (blocking acceptance): $($cleanupErrors -join ' | ')"
    }
}

function Invoke-SharedSchemaChecks($pg, $adminDsn, $dbA, $auditJson, $runtimeRole, $runtimePass) {
    Write-Output "3/5 Verifying all PostgreSQL function bodies with check_function_bodies = on..."
    $fnCheckSql = @'
BEGIN;
SET LOCAL check_function_bodies = on;
SELECT pg_get_functiondef(p.oid)
FROM pg_proc p
JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE n.nspname = 'public' AND p.prokind = 'f'
ORDER BY p.oid
\gexec
SELECT 'public_tables=' || count(*) FROM pg_tables WHERE schemaname = 'public';
SELECT 'public_functions=' || count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public' AND p.prokind = 'f';
SELECT 'migration=' || name FROM schema_migrations ORDER BY name;
ROLLBACK;
'@
    $fnOutput = Invoke-Psql $pg $adminDsn $dbA $fnCheckSql @('-Atq')
    $fnOutput | ForEach-Object { Write-Output "  $_" }

    $tablesLine = $fnOutput | Where-Object { $_ -match '^public_tables=(\d+)$' } | Select-Object -First 1
    $funcsLine = $fnOutput | Where-Object { $_ -match '^public_functions=(\d+)$' } | Select-Object -First 1
    if (-not $tablesLine -or [int]($tablesLine -replace 'public_tables=', '') -ne $auditJson.tables.Count -or $auditJson.tables.Count -lt 179) {
        throw "Unexpected public table count: $tablesLine (audit=$($auditJson.tables.Count))"
    }
    if (-not $funcsLine -or [int]($funcsLine -replace 'public_functions=', '') -ne $auditJson.routines.Count -or $auditJson.routines.Count -ne 62) {
        throw "Unexpected public function count: $funcsLine (audit=$($auditJson.routines.Count))"
    }

    Write-Output "4/5 Provisioning unprivileged runtime role ($runtimeRole) via deploy/postgres/provision-runtime.sql..."
    $createRoleSql = @"
CREATE ROLE $runtimeRole LOGIN NOINHERIT PASSWORD '$runtimePass';
REVOKE ALL ON DATABASE $dbA FROM PUBLIC;
GRANT CONNECT ON DATABASE $dbA TO $runtimeRole;
"@
    Invoke-Psql $pg $adminDsn $dbA $createRoleSql | Out-Null

    $provisionPath = Join-Path (Join-Path (Join-Path $RepoRoot 'deploy') 'postgres') 'provision-runtime.sql'
    $provisionSql = [IO.File]::ReadAllText($provisionPath)
    Invoke-Psql $pg $adminDsn $dbA $provisionSql @('-v', 'app_schema=public', '-v', "runtime_role=$runtimeRole") | Out-Null

    $rtUri = [UriBuilder]::new([Uri]$adminDsn)
    $rtUri.UserName = $runtimeRole
    $rtUri.Password = $runtimePass
    $rtUri.Path = "/$dbA"
    $rtDsnStr = $rtUri.Uri.AbsoluteUri

    Write-Output "5/5 Verifying runtime role CheckRuntimeSchema and append-only/ledger privilege denials..."
    Push-Location $BackendPath
    try {
        $env:ONES_DATABASE_URL = $rtDsnStr
        # search-reindex executes schema.CheckRuntimeSchema on startup and exits cleanly on an empty database.
        & go run -mod=readonly ./cmd/server search-reindex
        Assert-LastExitCode 'ones CLI CheckRuntimeSchema as unprivileged runtime role'
    } finally {
        Pop-Location
    }

    $negPrivSql = @"
SET ROLE $runtimeRole;
DO `$`$
BEGIN
    BEGIN
        PERFORM 1 FROM schema_migrations LIMIT 1;
        RAISE EXCEPTION 'runtime role unexpectedly read schema_migrations';
    EXCEPTION WHEN insufficient_privilege THEN
        NULL;
    END;
    BEGIN
        DELETE FROM audit_events WHERE false;
        RAISE EXCEPTION 'runtime role unexpectedly held DELETE on audit_events';
    EXCEPTION WHEN insufficient_privilege THEN
        NULL;
    END;
    BEGIN
        DELETE FROM project_config_revisions WHERE false;
        RAISE EXCEPTION 'runtime role unexpectedly held DELETE on project_config_revisions';
    EXCEPTION WHEN insufficient_privilege THEN
        NULL;
    END;
END
`$`$;
RESET ROLE;
"@
    Invoke-Psql $pg $adminDsn $dbA $negPrivSql | Out-Null
    Write-Output 'Schema, structural fingerprints, 62 function bodies, audit snapshot, and runtime role checks ALL PASSED.'
}

function Run-DocsCheck {
    $docsDir = Join-Path $RepoRoot 'docs'
    $docFiles = @(Get-ChildItem -Path $docsDir -Recurse -Filter '*.md')
    foreach ($name in @('README.md', 'CONTRIBUTING.md', 'AGENTS.md')) {
        $path = Join-Path $RepoRoot $name
        if (Test-Path -LiteralPath $path -PathType Leaf) {
            $docFiles += Get-Item -LiteralPath $path
        }
    }
    $tempHits = @(Select-String -Path $docFiles -Encoding UTF8 -Pattern '\]\((\.\./)+\.(?!github/)[a-zA-Z0-9_-][^)]*\)' -AllMatches)
    $wtHits = @(Select-String -Path $docFiles -Encoding UTF8 -Pattern '\]\((\.\./)+backend-(authz|arch|search|perf|import|eng|plan)/[^)]+\)' -AllMatches)
    $allHits = @($tempHits) + @($wtHits)

    # Auto-generated frozen 0fbf046 baseline inventories are verified byte-for-byte by
    # `cmd/archmap -check`; their historical links (e.g. files removed in C-A2) must remain
    # frozen rather than rewritten to HEAD.
    $frozenBaselineTargetExemptions = [Collections.Generic.HashSet[string]]::new([StringComparer]::OrdinalIgnoreCase)
    $null = $frozenBaselineTargetExemptions.Add('docs/arch/dependency-map.md')

    $missingTargets = [Collections.Generic.List[string]]::new()
    if ($VerifyDocTargets) {
        foreach ($df in $docFiles) {
            $relDoc = $df.FullName.Substring($RepoRoot.Length + 1).Replace('\', '/')
            if ($frozenBaselineTargetExemptions.Contains($relDoc)) {
                continue
            }
            $lines = Get-Content -LiteralPath $df.FullName -Encoding UTF8
            $inCode = $false
            $ln = 0
            foreach ($line in $lines) {
                $ln++
                if ($line -match '^\s*```') { $inCode = -not $inCode; continue }
                if ($inCode) { continue }
                $ms = [regex]::Matches($line, '\]\(([^)\s]+)(?:\s+"[^"]*")?\)')
                foreach ($m in $ms) {
                    $raw = $m.Groups[1].Value.Trim()
                    if ($raw -match '^(https?://|mailto:|file://|#)') { continue }
                    $pathPart = ($raw -split '#')[0]
                    if ([string]::IsNullOrWhiteSpace($pathPart) -or $pathPart -match '[:*?"<>|]') { continue }
                    $resolved = [IO.Path]::GetFullPath((Join-Path $df.DirectoryName ($pathPart -replace '/', '\')))
                    if (-not (Test-Path -LiteralPath $resolved)) {
                        $missingTargets.Add("${relDoc}:${ln} -> $raw")
                    }
                }
            }
        }
    }

    if ($allHits.Count -gt 0 -or $missingTargets.Count -gt 0) {
        if ($allHits.Count -gt 0) {
            Write-Output "Found $($allHits.Count) dangling relative link(s) to temporary root files or removed worktrees:"
            $allHits | ForEach-Object {
                $rel = $_.Path.Substring($RepoRoot.Length + 1).Replace('\', '/')
                Write-Output "  ${rel}:$($_.LineNumber): $($_.Line.Trim())"
            }
        }
        if ($missingTargets.Count -gt 0) {
            Write-Output "Found $($missingTargets.Count) broken relative target link(s):"
            $missingTargets | ForEach-Object { Write-Output "  $_" }
        }
        throw "Docs check failed (hygiene=$($allHits.Count), missingTargets=$($missingTargets.Count))"
    }
    Write-Output "Docs check passed ($($docFiles.Count) markdown files scanned; VerifyDocTargets=$([bool]$VerifyDocTargets); frozen snapshot excluded from live-HEAD check: docs/arch/dependency-map.md)."
}

switch ($Task) {
    'fmt' {
        Push-Location $BackendPath
        try {
            $gofmt = Resolve-ToolchainGofmt
            Write-Output "Formatting with active Go toolchain gofmt: $gofmt"
            & $gofmt -w .
            Assert-LastExitCode 'gofmt -w'
        } finally { Pop-Location }
    }

    'fmt-check' {
        Push-Location $BackendPath
        try {
            $gofmt = Resolve-ToolchainGofmt
            $goVer = (& go version).Trim()
            Write-Output "Checking formatting with $gofmt ($goVer)"
            $unformatted = @(& $gofmt -l .)
            Assert-LastExitCode 'gofmt -l'
            if ($unformatted.Count -gt 0) {
                $isWindowsHost = Test-IsWindowsHost
                $realDiffs = [Collections.Generic.List[string]]::new()
                if (-not $isWindowsHost -or $StrictLF) {
                    foreach ($f in $unformatted) { $realDiffs.Add($f) }
                } else {
                    # On pre-Monorepo Windows CRLF checkouts without -StrictLF, detect real style diffs.
                    $currentFile = ''
                    $minusBuf = [Collections.Generic.List[string]]::new()
                    $plusBuf = [Collections.Generic.List[string]]::new()
                    $state = @{ HasDiff = $false }
                    $flushHunk = {
                        if ($minusBuf.Count -ne $plusBuf.Count) {
                            $state.HasDiff = $true
                        } else {
                            for ($idx = 0; $idx -lt $minusBuf.Count; $idx++) {
                                if ($minusBuf[$idx] -ne $plusBuf[$idx]) {
                                    $state.HasDiff = $true
                                    break
                                }
                            }
                        }
                        $minusBuf.Clear()
                        $plusBuf.Clear()
                    }
                    & $gofmt -d . | ForEach-Object {
                        $line = $_
                        if ($line -match '^diff (\S+)\.orig (\S+)$') {
                            & $flushHunk
                            if ($currentFile -and $state.HasDiff) { $realDiffs.Add($currentFile) }
                            $currentFile = $Matches[2]
                            $state.HasDiff = $false
                        } elseif ($line.StartsWith('--- ') -or $line.StartsWith('+++ ') -or $line.StartsWith('@@ ')) {
                            & $flushHunk
                        } elseif ($line.StartsWith('-')) {
                            $minusBuf.Add($line.Substring(1).TrimEnd("`r"))
                        } elseif ($line.StartsWith('+')) {
                            $plusBuf.Add($line.Substring(1).TrimEnd("`r"))
                        } else {
                            & $flushHunk
                        }
                    }
                    Assert-LastExitCode 'gofmt -d'
                    & $flushHunk
                    if ($currentFile -and $state.HasDiff) { $realDiffs.Add($currentFile) }
                }
                if ($realDiffs.Count -gt 0) {
                    Write-Output 'Unformatted Go files:'
                    $realDiffs | ForEach-Object { Write-Output "  $_" }
                    throw "gofmt check failed ($($realDiffs.Count) file(s), StrictLF=$([bool]$StrictLF), IsWindows=$isWindowsHost)"
                }
                Write-Output "gofmt check passed (0 style diffs; $($unformatted.Count) Windows CRLF-only file(s); run with -StrictLF after .gitattributes LF checkout)."
            } else {
                Write-Output "gofmt check passed (StrictLF=$([bool]$StrictLF), IsWindows=$(Test-IsWindowsHost))."
            }
        } finally { Pop-Location }
    }

    'vet' {
        Push-Location $BackendPath
        try {
            & go vet -mod=readonly ./...
            Assert-LastExitCode 'go vet'
            Write-Output 'go vet passed.'
        } finally { Pop-Location }
    }

    'lint' {
        Invoke-Staticcheck 'U1000'
        Write-Output 'staticcheck U1000 passed.'
    }

    'lint-all' {
        Invoke-Staticcheck 'all'
        Write-Output 'staticcheck all passed.'
    }

    'docs-check' {
        Run-DocsCheck
    }

    'check-contracts' {
        Push-Location $BackendPath
        try {
            $prevTestDb = $env:ONES_TEST_DATABASE_URL
            $env:ONES_TEST_DATABASE_URL = ''
            try {
                $apiTests = @(
                    'TestOpenAPIMatchesRegisteredRoutes',
                    'TestProtoHTTPInventory',
                    'TestProtoHTTPTypes',
                    'TestProtoHTTPLiteralPrecedence',
                    'TestProtoRegistry',
                    'TestProtoHTTPAuthenticationBeforeBody',
                    'TestProtoHTTPCommentRoundTrip',
                    'TestBackendRoutePartition',
                    'TestGatewayContractIsolation',
                    'TestOpenAPIComponentSchemaReferencesResolve',
                    'TestAuthorizationHTTPBoundariesRejectUnacceptedCredentials',
                    'TestGeneratedPermissionDocumentMatchesCatalog',
                    'TestPermissionCatalogHasUnambiguousDecisionPoints',
                    'TestPermissionCatalogDraftAndSearchScopeForms',
                    'TestPermissionCatalogImportUsesOnlyWriteScope'
                )
                $cmdTests = @(
                    'TestAuthorizationProcessCatalogMatchesCommands',
                    'TestAuthorizationWorkflowWorkerCatalogMatchesRunner'
                )
                $apiPattern = '^(' + ($apiTests -join '|') + ')$'
                $cmdPattern = '^(' + ($cmdTests -join '|') + ')$'
                $apiReq = @($apiTests | ForEach-Object { "github.com/AsterLabsHQ/aster-server/internal/server/$_" })
                $cmdReq = @(
                    "github.com/AsterLabsHQ/aster-server/cmd/internal/cli/$($cmdTests[0])",
                    "github.com/AsterLabsHQ/aster-server/internal/server/worker/$($cmdTests[1])"
                )

                Write-Output 'Running OpenAPI YAML and semantic contract tests...'
                Invoke-GoTestJson @('./api') @('-run', '^TestOpenAPI(Contract|Baseline)$') $true @('github.com/AsterLabsHQ/aster-server/api/TestOpenAPIContract', 'github.com/AsterLabsHQ/aster-server/api/TestOpenAPIBaseline') @()
                Write-Output 'Running typed request, response and serialization contract tests...'
                $transportTests = @(
                    'TestComponentProjections',
                    'TestDocumentExamplesBindToMessages',
                    'TestBodyUsesGeneratedFields',
                    'TestComposedMapAndSentinel',
                    'TestConditionalHistoryAndFilters',
                    'TestNullEmptyAndZero',
                    'TestRepeatedAndInvalidParameters',
                    'TestBindRejectsCatalogDrift'
                )
                $transportPattern = '^(' + ($transportTests -join '|') + ')$'
                $transportReq = @($transportTests | ForEach-Object { "github.com/AsterLabsHQ/aster-server/internal/service/protohttp/$_" })
                Invoke-GoTestJson @('./internal/service/protohttp') @('-run', $transportPattern) $true $transportReq @()
                Write-Output 'Running API OpenAPI / authorization / permission catalog contract tests...'
                Invoke-GoTestJson @('./internal/server') @('-run', $apiPattern) $true $apiReq @()
                Write-Output 'Running CLI process & workflow worker catalog contract tests...'
                Invoke-GoTestJson @('./cmd/internal/cli', './internal/server/worker') @('-run', $cmdPattern) $true $cmdReq @()
                Write-Output 'All required contract tests passed.'
            } finally {
                $env:ONES_TEST_DATABASE_URL = $prevTestDb
            }
        } finally { Pop-Location }
    }

    'check-schema' {
        Run-CheckSchema $MigrationEntry $MigrationDirectory $MigrationFirstFile
    }

    'check-arch' {
        Push-Location $BackendPath
        try {
            & go tool wire diff ./cmd/...
            Assert-LastExitCode 'Generated injectors are stale. Run make wire'
            Write-Output 'Wire injector check passed.'
            $allPkgs = @(& go list -mod=readonly ./...)
            Assert-LastExitCode 'go list (check-arch)'
            $archPkgs = @($allPkgs | Where-Object { $_ -match '/tools/archguard$' })
            if ($archPkgs.Count -eq 0) {
                throw './tools/archguard package not found'
            }
            $reqArch = @(
                'github.com/AsterLabsHQ/aster-server/tools/archguard/TestArchitecture',
                'github.com/AsterLabsHQ/aster-server/tools/archguard/TestGatewayDependencies',
                'github.com/AsterLabsHQ/aster-server/tools/archguard/TestProtoDependencies',
                'github.com/AsterLabsHQ/aster-server/tools/archguard/TestProtoGuardRejectsLocalGeneration',
                'github.com/AsterLabsHQ/aster-server/tools/archguard/TestServiceBoundaries',
                'github.com/AsterLabsHQ/aster-server/tools/archguard/TestServerEntryPointLayout',
                'github.com/AsterLabsHQ/aster-server/tools/archguard/TestPackageGuardRejectsInvalidImports',
                'github.com/AsterLabsHQ/aster-server/tools/archguard/TestArchitectureRejectsCrossOwnerSQL',
                'github.com/AsterLabsHQ/aster-server/tools/archguard/TestSnapshotAdapterCannotIssueOtherStatements',
                'github.com/AsterLabsHQ/aster-server/tools/archguard/TestDuplicateHelperDriftGuard'
            )
            Write-Output "Running architecture guard package(s): $($archPkgs -join ', ')"
            Invoke-GoTestJson $archPkgs @() $true $reqArch @()
            Write-Output 'Architecture guard checks passed.'
        } finally { Pop-Location }
    }

    'test-unit' {
        Push-Location $BackendPath
        try {
            $prevTestDb = $env:ONES_TEST_DATABASE_URL
            $env:ONES_TEST_DATABASE_URL = ''
            try {
                & go test -mod=readonly -count=1 ./...
                Assert-LastExitCode 'unit tests'
                Write-Output 'Unit tests passed.'
            } finally {
                $env:ONES_TEST_DATABASE_URL = $prevTestDb
            }
        } finally { Pop-Location }
    }

    'test-pkg' {
        $pg = $null
        $prevTestDb = $env:ONES_TEST_DATABASE_URL
        $prevDbMode = $env:ONES_TEST_DB_MODE
        try {
            if (-not [string]::IsNullOrWhiteSpace($TestDbMode)) {
                $env:ONES_TEST_DB_MODE = $TestDbMode
            }
            if (-not [string]::IsNullOrWhiteSpace($DatabaseUrl)) {
                $env:ONES_TEST_DATABASE_URL = $DatabaseUrl
            } elseif (-not $NoEphemeralDb -and [string]::IsNullOrWhiteSpace($env:ONES_TEST_DATABASE_URL)) {
                $pg = Start-EphemeralPostgres 'ones-pkg-test'
                $env:ONES_TEST_DATABASE_URL = $pg.Dsn
            }
            Push-Location $BackendPath
            try {
                $effectiveMode = if ([string]::IsNullOrWhiteSpace($env:ONES_TEST_DB_MODE)) { 'schema' } else { $env:ONES_TEST_DB_MODE.ToLowerInvariant() }
                $pkgAllowedSkips = @($AllowedSkips)
                if ($effectiveMode -notin @('template', 'template-wal', 'template-filecopy')) {
                    $pkgAllowedSkips += 'github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture/TestTemplateHarnessLifecycleAndConcurrencyOnPostgres'
                }
                $extra = @('-p', '1', '-parallel', '2', '-timeout', '40m')
                if (-not [string]::IsNullOrWhiteSpace($Run)) {
                    $extra += @('-run', $Run)
                }
                Invoke-GoTestJson @($Pkg) $extra ([bool]$SkipGuard) $RequiredTests $pkgAllowedSkips
            } finally { Pop-Location }
        } finally {
            $env:ONES_TEST_DATABASE_URL = $prevTestDb
            $env:ONES_TEST_DB_MODE = $prevDbMode
            Stop-EphemeralPostgres $pg
        }
    }

    'test-all' {
        Invoke-WithRegressionLock "test-all ($BackendDir)" {
            $pg = $null
            $prevTestDb = $env:ONES_TEST_DATABASE_URL
            $prevDbMode = $env:ONES_TEST_DB_MODE
            $activeDsn = ''
            try {
                if (-not [string]::IsNullOrWhiteSpace($DatabaseUrl)) {
                    $env:ONES_TEST_DATABASE_URL = $DatabaseUrl
                    $activeDsn = $DatabaseUrl
                    # For external databases, keep caller's explicit -TestDbMode / ONES_TEST_DB_MODE
                    # (do not auto-enable FILE_COPY because it triggers an instance-wide checkpoint).
                    if (-not [string]::IsNullOrWhiteSpace($TestDbMode)) {
                        $env:ONES_TEST_DB_MODE = $TestDbMode
                    }
                } else {
                    $pg = Start-EphemeralPostgres 'ones-full-reg'
                    $env:ONES_TEST_DATABASE_URL = $pg.Dsn
                    $activeDsn = $pg.Dsn
                    if (-not [string]::IsNullOrWhiteSpace($TestDbMode)) {
                        $env:ONES_TEST_DB_MODE = $TestDbMode
                    } elseif ([string]::IsNullOrWhiteSpace($env:ONES_TEST_DB_MODE)) {
                        # Exclusive ephemeral container: safe to default to template-filecopy.
                        $env:ONES_TEST_DB_MODE = 'template-filecopy'
                    }
                }
                $effectiveMode = if ([string]::IsNullOrWhiteSpace($env:ONES_TEST_DB_MODE)) { 'schema' } else { $env:ONES_TEST_DB_MODE.ToLowerInvariant() }
                Write-Output "Running full PostgreSQL regression (ONES_TEST_DB_MODE=$effectiveMode, externalDB=$(-not [string]::IsNullOrWhiteSpace($DatabaseUrl)))..."

                $effectiveAllowedSkips = @($AllowedSkips)
                $fixtureTests = @('github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture/TestSchemaHarnessLifecycleAndResidualAuditOnPostgres')
                if ($effectiveMode -in @('template', 'template-wal', 'template-filecopy')) {
                    $fixtureTests += 'github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture/TestTemplateHarnessLifecycleAndConcurrencyOnPostgres'
                } else {
                    $effectiveAllowedSkips += 'github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture/TestTemplateHarnessLifecycleAndConcurrencyOnPostgres'
                }

                Push-Location $BackendPath
                try {
                    $allPkgs = @(& go list -mod=readonly ./...)
                    Assert-LastExitCode 'go list ./...'
                    Invoke-GoTestJson $allPkgs @('-p', '1', '-parallel', '2', '-timeout', '40m') $true $fixtureTests $effectiveAllowedSkips
                } finally { Pop-Location }

                $baseUri = [Uri]$activeDsn
                $baseDb = $baseUri.AbsolutePath.TrimStart('/')
                if ([string]::IsNullOrWhiteSpace($baseDb)) { $baseDb = 'postgres' }
                Assert-PostgresNoResidualTestResources $pg $activeDsn $baseDb

                & $PSCommandPath -Task vet -BackendDir $BackendDir
                Assert-LastExitCode 'vet'
                & $PSCommandPath -Task lint -BackendDir $BackendDir
                Assert-LastExitCode 'lint'
                & $PSCommandPath -Task check-contracts -BackendDir $BackendDir
                Assert-LastExitCode 'check-contracts'
                if ($StrictArch) {
                    & $PSCommandPath -Task check-arch -BackendDir $BackendDir -StrictArch
                    Assert-LastExitCode 'check-arch -StrictArch'
                } else {
                    & $PSCommandPath -Task check-arch -BackendDir $BackendDir
                    Assert-LastExitCode 'check-arch'
                }
            } finally {
                $env:ONES_TEST_DATABASE_URL = $prevTestDb
                $env:ONES_TEST_DB_MODE = $prevDbMode
                Stop-EphemeralPostgres $pg
            }
        }
    }

    'bench-fast' {
        Invoke-WithRegressionLock "bench-fast ($BackendDir)" {
            $prevDbUrl = $env:ONES_DATABASE_URL
            try {
                if (-not [string]::IsNullOrWhiteSpace($DatabaseUrl)) {
                    $env:ONES_DATABASE_URL = $DatabaseUrl
                } elseif ([string]::IsNullOrWhiteSpace($env:ONES_DATABASE_URL)) {
                    $port = if ($env:ONES_POSTGRES_PORT) { $env:ONES_POSTGRES_PORT } else { '55432' }
                    $pass = if ($env:ONES_POSTGRES_PASSWORD) { $env:ONES_POSTGRES_PASSWORD } else { 'ones_local' }
                    $env:ONES_DATABASE_URL = "postgres://ones:${pass}@127.0.0.1:${port}/ones_bench?sslmode=disable"
                }
                Push-Location $BackendPath
                try {
                    $perfOutDir = Join-Path (Join-Path $RepoRoot 'docs') 'perf'
                    & go run -mod=readonly ./cmd/server bench-fast --seed=42 "--out-dir=$perfOutDir"
                    Assert-LastExitCode 'ones bench-fast'
                } finally { Pop-Location }
            } finally {
                $env:ONES_DATABASE_URL = $prevDbUrl
            }
        }
    }

    'docker-build' {
        $dockerfile = Join-Path (Join-Path (Join-Path $RepoRoot 'deploy') 'docker') 'backend.Dockerfile'
        $buildArgs = @('build', '-f', $dockerfile, '-t', $ImageTag)
        $proxy = if (-not [string]::IsNullOrWhiteSpace($env:GOPROXY)) { $env:GOPROXY } else { (& go env GOPROXY 2>$null) }
        if (-not [string]::IsNullOrWhiteSpace($proxy)) {
            $buildArgs += @('--build-arg', "GOPROXY=$proxy")
        }
        $buildArgs += $BackendPath
        & docker @buildArgs
        Assert-LastExitCode 'docker build'
        Write-Output "Built Docker image $ImageTag successfully."
    }
}
