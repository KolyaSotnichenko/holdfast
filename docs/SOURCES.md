# Дослідження і книги

Не давай Claude усе одразу: контекст обмежений, і зайве заважає. Нижче вказано, що на якому етапі потрібне. Статті безплатні. Книги платні (крім однієї): купи й давай потрібні розділи зі свого примірника.

## Завжди під рукою (покласти в проєкт)

| Джерело | Навіщо |
|---|---|
| [Making CRDTs Byzantine Fault Tolerant](https://martin.kleppmann.com/papers/bft-crdt-papoc22.pdf), Kleppmann, 2022 | Основа нашої моделі даних: граф операцій із хешами, валідність із предків. Розділи 5, 6 SPEC |
| [Freenet whitepaper](https://freenet.org/whitepaper/) ([PDF](https://freenet.org/pdf/freenet-whitepaper.pdf)), Clarke, 2026 | Що робить конкурент і які проблеми сам визнає відкритими. Лише ідеї, код не відкривати |
| [Local-first software](https://www.inkandswitch.com/essay/local-first/), Ink & Switch, 2019 | Мова продукту: сім ідеалів, за якими нас оцінюватимуть розробники |

## M0: ядро

| Джерело | Навіщо |
|---|---|
| [A comprehensive study of Convergent and Commutative Replicated Data Types](https://hal.inria.fr/inria-00555588), Shapiro та ін., 2011 | Базова теорія збіжності |
| [Merkle-CRDTs](https://arxiv.org/abs/2004.00107), Sanjuán та ін., 2020 | Граф хешів як логічний годинник і транспорт |
| [Byzantine Eventual Consistency](https://arxiv.org/abs/2012.00472), Kleppmann і Howard, 2020 | Що взагалі можна гарантувати без консенсусу |
| [Keyhive: лабораторні нотатки](https://www.inkandswitch.com/keyhive/notebook/), Ink & Switch | Права доступу без сервера, відкликання. Потрібне для ACL-5 |

## M1: реплікація і ремонт

| Джерело | Навіщо |
|---|---|
| [High Availability, Scalable Storage, Dynamic Peer Networks: Pick Two](https://www.usenix.org/legacy/events/hotos03/tech/full_papers/blake/blake_html/), Blake і Rodrigues, 2003 | Чому хости мають бути стабільними (D-4). Коротка, прочитай сам |
| [Total Recall](https://www.usenix.org/conference/nsdi-04/total-recall-system-support-automated-availability-management), Bhagwan та ін., 2004 | Коли запускати ремонт, щоб не копіювати даремно (REP-2, REP-3) |
| [Using Name-Based Mappings to Increase Hit Rates](https://www.cs.ucr.edu/~ravi/Papers/Jrnl/HRW98.pdf), Thaler і Ravishankar, 1998 | Rendezvous hashing (REP-1) |
| [SWIM](https://research.google/pubs/swim-scalable-weakly-consistent-infection-style-process-group-membership-protocol), Das, Gupta, Motivala, 2002 ([PDF](https://courses.grainger.illinois.edu/cs425/fa2022/dsn02-SWIM.pdf)) | Виявлення збоїв без хибних тривог (REP-2) |
| [pgregory.net/rapid](https://pkg.go.dev/pgregory.net/rapid) | Тести властивостей і машин станів у Go |

## M2: мережа

| Джерело | Навіщо |
|---|---|
| [Kademlia](https://pdos.csail.mit.edu/6.824/papers/kademlia.pdf), Maymounkov і Mazières, 2002 | Як працює DHT, якою шукаємо хости (NET-3) |
| [The Sybil Attack](https://courses.csail.mit.edu/6.895/fall02/papers/Douceur/iptps02-douceur.pdf), Douceur, 2002 | Чому DHT не можна довіряти |
| [S/Kademlia](https://telematics.tm.kit.edu/publications/Files/267/SKademlia_slides_2007.pdf) (слайди), Baumgart і Mies, 2007 | Захист маршрутизації |
| [libp2p: підключення з браузера](https://blog.libp2p.io/docs/browser-connectivity/) та [WebRTC](https://connectivity.libp2p.io/docs/webrtc/) | Які транспорти працюють у яких браузерах (LC-5) |
| Документація [go-libp2p](https://github.com/libp2p/go-libp2p) | API. Перевір актуальну версію |

## M3: правила і синхронізація

| Джерело | Навіщо |
|---|---|
| [wazero](https://pkg.go.dev/github.com/tetratelabs/wazero) | Рантайм WebAssembly. Перевір актуальний шлях модуля й спосіб обмеження часу |
| [Range-Based Set Reconciliation](https://arxiv.org/abs/2212.13567), Meyer, 2022 | Швидша синхронізація (SYNC-6). Чернетка без рецензії |
| [Delta State Replicated Data Types](https://arxiv.org/abs/1603.01529), Almeida та ін., 2016 | Якщо знадобляться компактні дельти для клієнтів |

## M7: великі файли шматками

| Джерело | Навіщо |
|---|---|
| [High Availability in DHTs: Erasure Coding vs. Replication](https://publications.csail.mit.edu/abstracts/abstracts05/rodrigo3/rodrigo3.html), Rodrigues і Liskov, 2005 | Коли шматки вигідніші за повні копії, а коли ні (D-37) |

## Книги

| Книга | Які розділи давати |
|---|---|
| [Designing Data-Intensive Applications, 2-ге вид.](https://martin.kleppmann.com/2026/03/24/designing-data-intensive-applications-2e.html), Kleppmann і Riccomini, 2026 | Реплікація, проблеми розподілених систем, узгодженість. Головна книга проєкту |
| [Distributed Systems, 4-те вид.](https://www.distributed-systems.net), van Steen і Tanenbaum, 2023. Безплатна цифрова копія на сайті авторів | Іменування (DHT), координація, реплікація, відмовостійкість |
| [Database Internals](https://www.oreilly.com/library/view/database-internals/9781492040330/), Petrov, 2019 | Розділ 9 (виявлення збоїв), розділ 12 (антиентропія й поширення) |
| [Serious Cryptography, 2-ге вид.](https://nostarch.com/SeriousCrypto), Aumasson, 2024 | Автентифіковане шифрування, еліптичні криві, обмін ключами. Перед M4 |

## Чого не давати

- Репозиторії `github.com/freenet/*` та їхні форки (D-1).
- Випадкові пости про «власну криптографію».
