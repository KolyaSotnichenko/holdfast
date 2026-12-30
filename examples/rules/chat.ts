// Правила для чату: приймають лише повідомлення у форматі internal/chat із текстом до
// 1000 байтів. Мова AssemblyScript, збірка описана в README.md поруч.

// Розклад входу (RULE-2a).
const PARENTS = 72;
const PAYLOAD = 76;
const FIRST_PARENT = 80;
const PARENT_SIZE = 72;

const MAX_TEXT = 1000;

// Коди відмови, які побачить автор.
const BAD_FORMAT = 1;
const TEXT_TOO_LONG = 2;

let at: usize = 0;
let end: usize = 0;

export function alloc(size: i32): i32 {
  return heap.alloc(<usize>size) as i32;
}

export function validate(input: i32, length: i32): i32 {
  const base = <usize>input;
  at = base + FIRST_PARENT + <usize>load<u32>(base + PARENTS) * PARENT_SIZE;
  end = base + <usize>length;
  if (at + <usize>load<u32>(base + PAYLOAD) != end) return BAD_FORMAT;

  // Мапа з трьох полів: name, text, time.
  if (byte() != 0xa3) return BAD_FORMAT;
  if (!key(0x656d616e)) return BAD_FORMAT; // "name"
  if (head(3) < 0) return BAD_FORMAT;
  at += <usize>size;
  if (!key(0x74786574)) return BAD_FORMAT; // "text"
  if (head(3) < 0) return BAD_FORMAT;
  if (size > MAX_TEXT) return TEXT_TOO_LONG;
  at += <usize>size;
  if (!key(0x656d6974)) return BAD_FORMAT; // "time"
  if (head(0) < 0) return BAD_FORMAT;
  return at == end ? 0 : BAD_FORMAT;
}

let size: i64 = 0;

function byte(): i32 {
  if (at >= end) return -1;
  return <i32>load<u8>(at++);
}

// key читає назву поля з чотирьох літер.
function key(name: u32): bool {
  if (byte() != 0x64 || at + 4 > end) return false;
  at += 4;
  return load<u32>(at - 4) == name;
}

// head читає початок значення CBOR типу major і кладе довжину або число в size.
// Повертає -1, якщо там щось інше.
function head(major: i32): i32 {
  const first = byte();
  if (first < 0 || first >> 5 != major) return -1;
  const info = first & 31;
  size = info;
  if (info >= 24) {
    if (info > 27) return -1;
    size = 0;
    for (let n = 1 << (info - 24); n > 0; n--) {
      const next = byte();
      if (next < 0) return -1;
      size = (size << 8) | next;
    }
  }
  if (major != 0 && (size < 0 || size > <i64>(end - at))) return -1;
  return 0;
}
