# Torch

[Скачать Torch.exe](https://github.com/2dacik2/torch/releases/latest/download/Torch.exe)

Лаунчер Minecraft: Java Edition для Windows. Ставит любую версию из списка Mojang вместе с нужной ей Java.

- Настройки: `%APPDATA%\TorchLauncher`. Версии и миры лежат там же или в папке, выбранной в настройках; у каждой версии своя папка в `instances`.
- Тесты: `go test .`
- Сборка (нужен ещё `*.syso`, см. следующую строку): `GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui" -o Torch.exe .`
- Иконка и манифест: `python3 tools/icon.py`, затем `go run github.com/tc-hib/go-winres@latest make --arch amd64`
- На Linux и macOS программа печатает адрес страницы, которую нужно открыть в браузере.

## Обновления

Torch раз в час смотрит последний выпуск на GitHub и сам заменяет свой файл. Чтобы выпустить версию:

1. Поднять `appVersion` в `app.go` и версию в `winres/winres.json`, написать новости в `NEWS.md` (одна строка).
2. Отправить в `main`, затем отправить метку, например `v1.6.0`.

Дальше GitHub сам прогоняет тесты, собирает `Torch.exe` и публикует выпуск.

Неофициальная программа, не связана с Mojang и Microsoft.
