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

        packages.default = pkgs.buildGoModule {
          pname = "akvarelo";
          version = "0.1.0";
          src = ./.;
          vendorHash = null;
          subPackages = [ "cmd/akvarelo" ];
          meta = {
            description = "Interactive NetFlow graph for Akvorado data in ClickHouse";
            license = pkgs.lib.licenses.mit;
            mainProgram = "akvarelo";
          };
        };
      });
}
