param([string]$GoExecutable='go', [string]$OutputDirectory=(Join-Path $PSScriptRoot 'dist'),
      [string]$CodecArchives, [string]$EngineArchive, [string]$PythonExecutable='python')
$ErrorActionPreference='Stop'
Push-Location -LiteralPath $PSScriptRoot
try {
    [void][IO.Directory]::CreateDirectory($OutputDirectory)
    if ($CodecArchives -and $EngineArchive) {
        & $PythonExecutable -B -c "import sys,runpy;sys.path.insert(0,'codec');runpy.run_path('codec/build_runtime.py',run_name='__main__')" $CodecArchives $EngineArchive (Join-Path $OutputDirectory 'codec')
        if ($LASTEXITCODE -ne 0) { throw 'Не удалось собрать комплект кодека' }
    } elseif (!(Test-Path -LiteralPath (Join-Path $OutputDirectory 'codec/engine/ibcmd-rs.exe'))) {
        throw 'Для первой сборки укажите -CodecArchives и -EngineArchive'
    }
    & $GoExecutable build -mod=readonly -trimpath -ldflags '-s -w' -o (Join-Path $OutputDirectory 'bslunpack.exe') ./cmd/bslunpack
    if ($LASTEXITCODE -ne 0) { throw 'Не удалось собрать bslunpack.exe' }
} finally {
    Pop-Location
}
