param(
    [string]$GoExecutable = 'go',
    [string]$OutputDirectory = (Join-Path $PSScriptRoot 'dist'),
    [string]$EngineBinary = '',
    [switch]$BuildEngine,
    [switch]$SkipEngine,
    [string]$CargoExecutable = 'cargo'
)
$ErrorActionPreference = 'Stop'
Push-Location -LiteralPath $PSScriptRoot
try {
    [void][IO.Directory]::CreateDirectory($OutputDirectory)
    $engineDstDir = Join-Path $OutputDirectory 'codec\engine'
    $engineDst = Join-Path $engineDstDir 'ibcmd-rs.exe'
    $ibcmdRepo = Join-Path (Split-Path -Parent $PSScriptRoot) 'ibcmd-rs'

    if (!$SkipEngine) {
        if ($BuildEngine) {
            if (!(Test-Path -LiteralPath (Join-Path $ibcmdRepo 'Cargo.toml'))) {
                throw "Не найден репозиторий ibcmd-rs: $ibcmdRepo"
            }
            & $CargoExecutable build --manifest-path (Join-Path $ibcmdRepo 'Cargo.toml') --release --bin ibcmd-rs
            if ($LASTEXITCODE -ne 0) { throw 'Не удалось собрать ibcmd-rs.exe' }
            $EngineBinary = Join-Path $ibcmdRepo 'target\release\ibcmd-rs.exe'
        } elseif (!$EngineBinary) {
            $candidate = Join-Path $ibcmdRepo 'target\release\ibcmd-rs.exe'
            if (Test-Path -LiteralPath $candidate) {
                $EngineBinary = $candidate
            }
        }

        if ($EngineBinary) {
            if (!(Test-Path -LiteralPath $EngineBinary)) {
                throw "Не найден ibcmd-rs.exe: $EngineBinary"
            }
            # Clean legacy Python runtime if present in dist/codec
            $codecDir = Join-Path $OutputDirectory 'codec'
            if (Test-Path -LiteralPath $codecDir) {
                Get-ChildItem -LiteralPath $codecDir -Force | Where-Object { $_.Name -ne 'engine' } | Remove-Item -Recurse -Force
            }
            [void][IO.Directory]::CreateDirectory($engineDstDir)
            Copy-Item -LiteralPath $EngineBinary -Destination $engineDst -Force
        } elseif (!(Test-Path -LiteralPath $engineDst)) {
            throw 'Не найден ibcmd-rs.exe. Укажите -EngineBinary или -BuildEngine.'
        }
    }

    & $GoExecutable build -mod=readonly -trimpath -ldflags '-s -w' -o (Join-Path $OutputDirectory 'bslunpack.exe') ./cmd/bslunpack
    if ($LASTEXITCODE -ne 0) { throw 'Не удалось собрать bslunpack.exe' }
} finally {
    Pop-Location
}
