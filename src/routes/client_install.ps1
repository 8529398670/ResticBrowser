# Links this computer to a Restic Browser server:
#   & ([scriptblock]::Create((irm https://SERVER/api/client/install.ps1))) https://SERVER TOKEN
# It downloads one program and runs its "install", which puts it in this
# user's own folder and starts it. Nothing needs an administrator.
param( [string]$Server , [string]$Token )
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
if ( -not $Server -or -not $Token ) { throw 'Copy the whole command from the Clients screen.' }
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
$folder = Join-Path ([IO.Path]::GetTempPath()) ( 'restic-client-' + [guid]::NewGuid() )
New-Item -ItemType Directory -Path $folder | Out-Null
try {
	$program = Join-Path $folder 'restic-client.exe'
	Write-Host 'Downloading the client...'
	Invoke-WebRequest -UseBasicParsing -Uri "$Server/api/client/programs/windows" -Headers @{ 'X-Restic-Client' = $Token } -OutFile $program
	& $program install $Server $Token
	if ( $LASTEXITCODE -ne 0 ) { throw 'The install did not finish.' }
} finally {
	Remove-Item -Recurse -Force $folder -ErrorAction SilentlyContinue
}
