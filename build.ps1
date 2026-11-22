param([string]$GoExecutable='go', [string]$OutputDirectory=(Join-Path $PSScriptRoot 'dist'),
      [string]$CodecArchives, [string]$EngineArchive, [string]$EngineSource,
      [string]$PythonExecutable='python', [string]$CargoExecutable='cargo')
$ErrorActionPreference='Stop'
Push-Location -LiteralPath $PSScriptRoot
try {
    [void][IO.Directory]::CreateDirectory($OutputDirectory)
    if ($CodecArchives -or $EngineArchive -or $EngineSource) {
        if (!$CodecArchives -or !$EngineArchive -or !$EngineSource) {
            throw 'Укажите -CodecArchives, -EngineArchive и -EngineSource'
        }
        & $PythonExecutable -B -c "import sys,runpy;sys.path.insert(0,'codec');runpy.run_path('codec/build_runtime.py',run_name='__main__')" $CodecArchives $EngineArchive $EngineSource (Join-Path $OutputDirectory 'codec') --cargo $CargoExecutable
        if ($LASTEXITCODE -ne 0) { throw 'Не удалось собрать комплект кодека' }
    } elseif (!(Test-Path -LiteralPath (Join-Path $OutputDirectory 'codec/engine/ibcmd-rs.exe'))) {
        throw 'Для первой сборки укажите -CodecArchives, -EngineArchive и -EngineSource'
    }
    & $GoExecutable build -mod=readonly -trimpath -ldflags '-s -w' -o (Join-Path $OutputDirectory 'bslunpack.exe') ./cmd/bslunpack
    if ($LASTEXITCODE -ne 0) { throw 'Не удалось собрать bslunpack.exe' }
    if (!$CodecArchives) {
        foreach ($scriptName in 'xml_codec.py', 'storage.py', 'forms851.py') {
            Copy-Item -LiteralPath (Join-Path $PSScriptRoot "codec/$scriptName") -Destination (Join-Path $OutputDirectory "codec/$scriptName") -Force
        }
    }
} finally {
    Pop-Location
}
