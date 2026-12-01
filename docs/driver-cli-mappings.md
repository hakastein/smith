# Поля драйверов и механизмы CLI

Новое поле `drivers.Args` добавляет сюда строку. Измерено на Claude Code 2.1.316, codex-cli 0.166, gpt-5.6-terra.

| Поле | Claude Code | Codex |
|---|---|---|
| `Thinking` | `showThinkingSummaries` оставляет пустые блоки в `-p`. `highlights` вне Anthropic откатывается к `omitted`. | Ответ OpenAI одинаков при обоих значениях `show_raw_agent_reasoning`. На gpt-5.6-terra `detailed` даёт только заголовки. |

## Как измерить поле

- Для `Thinking` бери задачу, вызывающую размышление. Простую задачу adaptive thinking может пропустить.
- Действие `--disable multi_agent` измеряй на целевой версии.
