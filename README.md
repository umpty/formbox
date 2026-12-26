<img src=".github/logo.svg" width="72" height="72" alt="">

# formbox

Self hosted endpoint for the forms of static sites that stores every entry, sends it on and gives it back when it cannot.

Not released yet.

## Install and update

Linux and macOS:

```sh
curl -fsSL https://raw.githubusercontent.com/umpty/install/main/install.sh | sh -s -- formbox
```

Windows:

```powershell
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/umpty/install/main/install.ps1))) -Name formbox
```

Run the same command again to update. With Homebrew: `brew install umpty/tap/formbox` and `brew upgrade`.

## Usage

```sh
formbox
```

## Development

```sh
make check
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE)
