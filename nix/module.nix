# NixOS module: `any run` as a systemd service. The flake sets the
# default of `package`. The account is not part of it: sign in once with
# `any --addr <addr> auth login` after the first start.
{ config, lib, ... }:

let
  cfg = config.services.any;
  stateDir = "/var/lib/any";
in
{
  options.services.any = {
    enable = lib.mkEnableOption "the any server (`any run`)";

    package = lib.mkOption {
      type = lib.types.package;
      description = "The any package to run.";
    };

    addr = lib.mkOption {
      type = lib.types.str;
      default = "127.0.0.1:2046";
      description = "Address the server binds, as `host:port`.";
    };

    configFile = lib.mkOption {
      type = lib.types.nullOr lib.types.path;
      default = null;
      description = "A config.yaml (`--config`). `null` runs with the defaults: the production network.";
    };

    extraArgs = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      example = [ "--log-level" "debug" ];
      description = "More arguments for `any run`.";
    };
  };

  config = lib.mkIf cfg.enable {
    # the CLI, for `any --addr <addr> auth login` and the other client commands
    environment.systemPackages = [ cfg.package ];

    systemd.services.any = {
      description = "any server";
      wantedBy = [ "multi-user.target" ];
      wants = [ "network-online.target" ];
      after = [ "network-online.target" ];
      startLimitIntervalSec = 0;

      environment.HOME = stateDir;

      serviceConfig = {
        ExecStart = lib.escapeShellArgs (
          [ (lib.getExe cfg.package) "run" "--addr" cfg.addr "--data-dir" stateDir ]
          ++ lib.optionals (cfg.configFile != null) [ "--config" "${cfg.configFile}" ]
          ++ cfg.extraArgs
        );
        Restart = "always";
        RestartSec = 5;

        # the data directory is the account: /var/lib/any (kept in
        # /var/lib/private/any, owned by the service)
        DynamicUser = true;
        StateDirectory = "any";
        WorkingDirectory = stateDir;
      };
    };
  };
}
