# Install the aura binary from a GitHub release, on Windows.
#
#   irm https://raw.githubusercontent.com/DeepAxiom/deepaxiom_aura/main/scripts/install.ps1 | iex
#
# The same five steps as scripts/install.sh, and it stops at the first that
# fails: work out the architecture, download that one binary and the release's
# SHA256SUMS, check the signature on SHA256SUMS if cosign is installed (and say
# so plainly if it is not), check the binary against SHA256SUMS, and put it at
# $env:AURA_INSTALL_DIR\aura.exe (default %LOCALAPPDATA%\Programs\aura).
#
# It installs the version written below unless $env:AURA_VERSION says
# otherwise: what a command installs should not change without a commit.
# Nothing here needs an elevated prompt and it does not touch PATH.
#
#   $env:AURA_VERSION = 'v0.4.0'          another release
#   $env:AURA_INSTALL_DIR = 'C:\tools'    another place
#   $env:AURA_REQUIRE_SIGNATURE = '1'     fail, rather than warn, without cosign
# Everything runs inside one script block, so that piping this file into iex
# leaves no variables and no changed preferences behind in your session.
& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'

    $version = if ($env:AURA_VERSION) { $env:AURA_VERSION } else { 'v0.5.0' }
    $repo = 'DeepAxiom/deepaxiom_aura'
    $dir = if ($env:AURA_INSTALL_DIR) { $env:AURA_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\aura' }
    $identity = "^https://github.com/$repo/.github/workflows/release.yml@.*$"
    $issuer = 'https://token.actions.githubusercontent.com'

    if ($version -notmatch '^v\d+\.\d+\.\d+') { throw "AURA_VERSION must look like v0.5.0, not '$version'" }

    # PROCESSOR_ARCHITEW6432 is set when a 32-bit shell runs on a 64-bit system,
    # and names the real one.
    $machine = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $arch = switch ($machine) {
        'AMD64' { 'amd64' }
        'ARM64' { 'arm64' }
        default { throw "no binary for $machine; the release has amd64 and arm64" }
    }

    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

    $asset = "aura-windows-$arch.exe"
    $base = "https://github.com/$repo/releases/download/$version"
    $tmp = Join-Path ([IO.Path]::GetTempPath()) ("aura-install-" + [Guid]::NewGuid().ToString('N'))
    New-Item -ItemType Directory -Path $tmp | Out-Null

    function Get-ReleaseFile([string]$name) {
        $out = Join-Path $tmp $name
        try {
            Invoke-WebRequest -UseBasicParsing -Uri "$base/$name" -OutFile $out
        } catch {
            throw "could not download $base/$name (is there a $version release?): $($_.Exception.Message)"
        }
        return $out
    }

    try {
        Write-Host "aura $version for windows/$arch"
        $bin = Get-ReleaseFile $asset
        $sums = Get-ReleaseFile 'SHA256SUMS'

        # The signature first: a checksum only proves the file matches a list, and
        # the list came from the same place the file did.
        $cosign = Get-Command cosign -ErrorAction SilentlyContinue
        if ($cosign) {
            $sig = Get-ReleaseFile 'SHA256SUMS.sig'
            $pem = Get-ReleaseFile 'SHA256SUMS.pem'
            & $cosign.Source verify-blob `
                --certificate-identity-regexp $identity `
                --certificate-oidc-issuer $issuer `
                --signature $sig --certificate $pem $sums | Out-Null
            if ($LASTEXITCODE -ne 0) {
                throw "SHA256SUMS is not signed by this repository's release workflow; nothing was installed"
            }
            Write-Host "  signature   SHA256SUMS was signed by $repo's release workflow"
        } elseif ($env:AURA_REQUIRE_SIGNATURE -eq '1') {
            throw 'cosign is not installed and AURA_REQUIRE_SIGNATURE=1; nothing was installed'
        } else {
            Write-Host '  signature   NOT CHECKED: cosign is not installed, so who built this file was not verified'
            Write-Host "              (https://github.com/$repo/blob/main/SECURITY.md#verifying-a-release)"
        }

        $want = $null
        foreach ($line in Get-Content $sums) {
            $parts = $line -split '\s+', 2
            if ($parts.Count -eq 2 -and $parts[1].TrimStart('*') -eq $asset) { $want = $parts[0].ToLowerInvariant() }
        }
        if (-not $want) { throw "SHA256SUMS for $version does not list $asset" }
        $got = (Get-FileHash -Algorithm SHA256 -Path $bin).Hash.ToLowerInvariant()
        if ($want -ne $got) {
            throw "checksum mismatch for ${asset}: SHA256SUMS says $want, the download is $got; nothing was installed"
        }
        Write-Host "  checksum    $got"

        New-Item -ItemType Directory -Force -Path $dir | Out-Null
        $dest = Join-Path $dir 'aura.exe'
        Move-Item -Force -Path $bin -Destination $dest
        Write-Host "  installed   $dest"
        Write-Host ''
        Write-Host "Try it:  & '$dest' demo"
        Write-Host "(to call it as plain 'aura', add $dir to your PATH)"
    } finally {
        Remove-Item -Recurse -Force -Path $tmp -ErrorAction SilentlyContinue
    }
}
