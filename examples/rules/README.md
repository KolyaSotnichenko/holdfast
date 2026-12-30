# Приклад правил

`chat.ts` це правила для чату: хости приймають лише повідомлення в правильному форматі з текстом до 1000 байтів. Мова: [AssemblyScript](https://www.assemblyscript.org/), схожа на TypeScript. Підійде будь-який компілятор у WebAssembly, якщо модуль не має імпортів і рухомої коми. Точні вимоги описує [розділ 7 SPEC](../../docs/SPEC.md#7-правила-застосунку-етап-m3).

Зібрати:

```sh
npx --package assemblyscript@0.28.21 asc chat.ts -O --runtime stub --use abort= --initialMemory 1 -o chat.wasm
```

Створити чат із цими правилами:

```sh
holdfastd chat create --rules chat.wasm --host КОД …
```

Готовий `chat.wasm` лежить поруч, його перевіряють тести `internal/rules`.
