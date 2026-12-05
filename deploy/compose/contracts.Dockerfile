FROM ghcr.io/foundry-rs/foundry:v1.10.1 AS deploy
COPY --chown=foundry:foundry contracts/foundry.toml /home/foundry/contracts/foundry.toml
COPY --chown=foundry:foundry contracts/src /home/foundry/contracts/src
# Only the sources the contracts import, not the library's tests, docs and history.
COPY --chown=foundry:foundry contracts/lib/openzeppelin-contracts/contracts /home/foundry/contracts/lib/openzeppelin-contracts/contracts
WORKDIR /home/foundry/contracts
RUN forge build
COPY deploy/compose/deploy-contracts.sh /home/foundry/deploy-contracts.sh
ENTRYPOINT ["/bin/sh", "/home/foundry/deploy-contracts.sh"]

FROM deploy AS test
COPY --chown=foundry:foundry contracts/test /home/foundry/contracts/test
COPY --chown=foundry:foundry contracts/lib/forge-std /home/foundry/contracts/lib/forge-std
RUN forge build
ENTRYPOINT ["/bin/sh", "-c", "forge fmt --check && forge test"]
