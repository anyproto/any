# The `any` binary with the local embedder: what `make build` produces,
# built in the nix sandbox. The llama.cpp libs come from the release that
# internal/indexer/llamacpp_release.go pins.
{ lib, stdenv, buildGoModule, fetchurl, makeWrapper, libffi, vulkan-loader, rev ? "dev" }:

let
  pkg = "github.com/anyproto/any";

  llamaRelease =
    let
      line = lib.findFirst (lib.hasPrefix "const llamaCppRelease")
        (throw "no llamaCppRelease const in internal/indexer/llamacpp_release.go")
        (lib.splitString "\n" (builtins.readFile ../internal/indexer/llamacpp_release.go));
    in
    builtins.head (builtins.match ''[^"]*"([^"]+)".*'' line);

  # One hash for each archive of the pinned release. A bump of the pin
  # needs a new row: `nix store prefetch-file <url>` prints the hash.
  llamaHashes = {
    b11600 = {
      ubuntu-vulkan-x64 = "sha256-P05PQZgBcLCNjGTz+4imus1kH41iinJG41GevAEv+YA=";
      ubuntu-vulkan-arm64 = "sha256-N9280CMCxNKndWmImNKpQpw3WdLLakfr6bPdF2RPCT4=";
    };
  };
  llamaPlatform = {
    x86_64-linux = "ubuntu-vulkan-x64";
    aarch64-linux = "ubuntu-vulkan-arm64";
  }.${stdenv.hostPlatform.system};

  # The lib set scripts/fetch-llamacpp.sh stages, with its VERSION stamp.
  llamacpp = stdenv.mkDerivation {
    pname = "any-llamacpp-libs";
    version = llamaRelease;
    src = fetchurl {
      url = "https://github.com/ggml-org/llama.cpp/releases/download/${llamaRelease}/llama-${llamaRelease}-bin-${llamaPlatform}.tar.gz";
      hash = llamaHashes.${llamaRelease}.${llamaPlatform}
        or (throw "nix/package.nix has no hash for llama.cpp ${llamaRelease} ${llamaPlatform}");
    };
    sourceRoot = ".";
    installPhase = ''
      mkdir -p $out
      find . \( -name '*-impl*' -o -name '*mtmd*' \) -delete
      find . -name '*.so*' -exec cp -P {} $out/ \;
      license="$(find . -name 'LICENSE*' | head -1)"
      [ -n "$license" ] && cp "$license" $out/LICENSE
      echo "${llamaRelease}-${llamaPlatform}" > $out/VERSION
    '';
    # upstream binaries: loaded as they are, as on any other distro
    dontFixup = true;
  };
in
buildGoModule {
  pname = "any";
  version = rev;

  src = lib.cleanSource ../.;
  # changes with go.mod / go.sum: a build with a stale value prints the new one
  vendorHash = "sha256-P7oqMCGcMSN2aH7aX9r57M+ZoUm0NkhOk+4t33LYucQ=";

  subPackages = [ "cmd/any" ];
  tags = [ "llamacpp" ];
  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-w"
    "-X ${pkg}/internal/version.Version=${rev}"
    "-X ${pkg}/internal/version.Commit=${rev}"
  ];
  doCheck = false;

  nativeBuildInputs = [ makeWrapper ];

  # The embedder loads everything with dlopen: libffi by name, the
  # llama.cpp libs from $YZMA_LIB, and those need libstdc++ / libgomp
  # (and the Vulkan loader for GPU offload).
  postInstall = ''
    wrapProgram $out/bin/any \
      --set-default YZMA_LIB ${llamacpp} \
      --prefix LD_LIBRARY_PATH : ${lib.makeLibraryPath [ libffi stdenv.cc.cc.lib vulkan-loader ]}
  '';

  passthru = { inherit llamacpp; };

  meta = {
    description = "any: an HTTP/JSON server and CLI over any-sync-sdk";
    homepage = "https://github.com/anyproto/any";
    license = lib.licenses.mit;
    mainProgram = "any";
    platforms = [ "x86_64-linux" "aarch64-linux" ];
  };
}
