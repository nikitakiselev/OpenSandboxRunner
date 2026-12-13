# SNX

Правьте HTTP API, OpenAPI, MCP и тесты в одном коммите. Контракт хранится в `internal/snx/openapi.json`.
У каждой операции должен быть одноимённый инструмент MCP. Сохраняйте соответствие полей, обязательности,
значений по умолчанию, результатов и ошибок. Для NDJSON и файлов проверяйте обе формы передачи в тестах.

Для локальной проверки на Linux включите `git config core.hooksPath .githooks`.
Перед коммитом запускайте `go test ./internal/snx -run '^TestContractParity$' -count=1`.
Полная проверка на Linux — `go test -race ./...`.
