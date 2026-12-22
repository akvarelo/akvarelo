{
  description = "Akvarelo - interactive NetFlow graph on top of Akvorado/ClickHouse";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    flake-utils.url = "github:numtide/flake-utils";
  };

  outputs = { self, nixpkgs, flake-utils }:
    flake-utils.lib.eachDefaultSystem (system:
      let
        pkgs = import nixpkgs { inherit system; };
      in
      {
        devShells.default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gopls
            gotools
            go-tools
            golangci-lint
            curl
            jq
          ];

          shellHook = ''
            export GOPATH="''${XDG_CACHE_HOME:-$HOME/.cache}/akvarelo/go"
            export GOBIN="$GOPATH/bin"
            export PATH="$GOBIN:$PATH"
            echo "akvarelo dev shell - go $(go version | cut -d' ' -f3)"
            echo "  go run ./cmd/akvarelo -demo      # prototype with demo data on :8080"
            echo "  go test ./...                   # tests"
          '';
        };

        # Container image without Docker: nix build .#image, then
        # docker load < result.
        packages.image = pkgs.dockerTools.buildLayeredImage {
          name = "akvarelo";
          tag = "local";
          contents = [ self.packages.${system}.default pkgs.cacert ];
          fakeRootCommands = ''
            mkdir -p data && chown 65532:65532 data
          '';
          config = {
            Entrypoint = [ "/bin/akvarelo" ];
            Cmd = [ "-demo" "-listen" ":8080" ];
            User = "65532:65532";
            Env = [ "PATH=/bin" "SSL_CERT_FILE=/etc/ssl/certs/ca-bundle.crt" ];
            ExposedPorts."8080/tcp" = { };
          };
        };

        packages.default = pkgs.buildGoModule {
          pname = "akvarelo";
          version = "0.1.0";
          src = ./.;
          vendorHash = "sha256-d+M6BbUQ1BV8vDroXmSC1OwGCnWkxKs7uLMIoF9SLWI=";
          subPackages = [ "cmd/akvarelo" ];
          # 0.1.0-<commit>, with "-dirty" for uncommitted changes
          ldflags = [ "-s" "-w" "-X main.version=0.1.0-${self.shortRev or self.dirtyShortRev or "dev"}" ];
          meta = {
            description = "Interactive NetFlow graph for Akvorado data in ClickHouse";
            license = pkgs.lib.licenses.mit;
            mainProgram = "akvarelo";
          };
        };
      });
}
