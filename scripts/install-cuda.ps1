# install-cuda.ps1
# Installs what a CUDA build with Ninja needs, after whisper.cpp v1.9.6's
# release.yml, and puts it in CUDA_PATH and PATH for the next steps of a GitHub
# job. The versions and hashes are from NVIDIA's redistrib_12.4.1.json. That is
# CUDA 12.4 Update 1; whisper.cpp uses the same files and calls them 12.4.0.
# Left out are the parts that ggml doesn't use: nvrtc, nvtx, nvprof, the profiler
# API and the MSBuild integration.
$ErrorActionPreference = 'Stop'

$url = 'https://developer.download.nvidia.com/compute/cuda/redist'
$parts = @(
    @('cuda_cudart', '12.4.127', '6a1c32e68ee1a95ca17334691ff9ad1ffe7f352c24a083d55e4c96b8063b2bcb'),
    @('cuda_nvcc', '12.4.131', '3b14cf8dd9dda4a3b1a9682270d46eef775f018e17650187a8a448a06111f2b8'),
    @('cuda_cccl', '12.4.127', '908742d8f3c6fdd6d1d6316a7b919b5c506474f9551f491aa7335cb4f50bffbd'),
    @('libcublas', '12.4.5.8', '698140f12da055a3709eee2e022fcfe7bc8edf31f30115e3f7a5c877a9491de5')
)

$toolkit = Join-Path $env:ProgramFiles 'NVIDIA GPU Computing Toolkit\CUDA\v12.4'
$work = Join-Path ([IO.Path]::GetTempPath()) ([IO.Path]::GetRandomFileName())
New-Item -ItemType Directory -Force $toolkit, $work | Out-Null

foreach ($part in $parts) {
    $name, $version, $sha256 = $part
    $dir = "$name-windows-x86_64-$version-archive"
    $zip = Join-Path $work "$dir.zip"
    curl.exe -fsSL --retry 3 -o $zip "$url/$name/windows-x86_64/$dir.zip"
    if ($LASTEXITCODE -ne 0) { throw "can't download $dir.zip" }
    $got = (Get-FileHash -Algorithm SHA256 $zip).Hash
    if ($got -ne $sha256) { throw "$dir.zip has sha256 $got, want $sha256" }
    Expand-Archive $zip $work
    Copy-Item (Join-Path $work "$dir/*") $toolkit -Recurse -Force
}

$bin = Join-Path $toolkit 'bin'
& (Join-Path $bin 'nvcc.exe') --version
if ($LASTEXITCODE -ne 0) { throw "nvcc doesn't run" }
$bin | Out-File $env:GITHUB_PATH -Append -Encoding utf8
"CUDA_PATH=$toolkit" | Out-File $env:GITHUB_ENV -Append -Encoding utf8
