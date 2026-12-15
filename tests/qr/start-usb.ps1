$ErrorActionPreference='Stop'
Set-Location $PSScriptRoot/../..
$env:QR_GO=(Resolve-Path ../qr-toolchain/go/bin/go.exe).Path
$env:QR_USB='1'
if(Test-Path ../qr-web-view/pc/service/index.html){$env:QR_VIEW=(Resolve-Path ../qr-web-view).Path}
$adb="$env:LOCALAPPDATA/Android/Sdk/platform-tools/adb.exe"
& $adb reverse --no-rebind tcp:18582 tcp:18582
if($LASTEXITCODE -ne 0){throw 'Connect one authorized USB Android device.'}
try {
 Write-Output 'Open http://127.0.0.1:18581/pc/service/ after the test server starts. Expires in 8 minutes.'
 node tests/qr/fixture.mjs
} finally {
 & $adb reverse --remove tcp:18582
}
