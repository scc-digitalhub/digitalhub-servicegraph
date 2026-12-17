<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Receipts into records, with the model's reading checked

An office receives photographed receipts, for expense claims or for reimbursements. For each picture, OCR reads the text and a vision model fills in a record under a JSON schema, both at once. The graph then checks the record before it is trusted:

- the lines add up to the total;
- the total is printed on the receipt, as OCR read it;
- the date has the shape of a date;
- the Italian VAT number (partita IVA) has a correct check digit.

A record that passes goes to the records system; one that fails goes to a review queue, with the checks that failed. The caller gets the record either way.

```
picture ──▶ ensemble ─┬─ OCR: the text ───────────────────┐ checks in CEL                    switch ── all pass ──▶ records
                      └─ vision model: the record (schema) ┘ (sum, total, date, VAT check digit)     └─ else ──────▶ review
```

What it shows:

- **Model output checked as data**: the vision model's record is tested with arithmetic and a check-digit algorithm in CEL, not trusted as it comes.
- **Two readers for two jobs**: the vision model understands the layout (which line is an item, which is the total); OCR copies characters exactly. The VAT number and the total are checked against what OCR read.
- **An ensemble of a plain HTTP service and the OpenAI node** on the same picture.

Inspired by Roboflow's OCR and LMM workflows and by "Ask Image" in the Google AI Edge Gallery.

## Set up

From this folder:

```sh
docker compose up -d
```

It starts [ocr-server](../ocr-server/) (port 8088; PaddleOCR's models run by RapidOCR with ONNX Runtime, about 0.4 GB) and the receiver of [ppe-compliance](../ppe-compliance/) (port 8095), which stands in for the records system and the review queue. The vision model (`gemma3`) comes from [Ollama](https://ollama.com) on this machine; `docker compose --profile ollama up -d` runs it in a container instead.

The two receipts, [`receipt-cafe.png`](receipt-cafe.png) and [`receipt-hardware.png`](receipt-hardware.png), are drawn by [`make_receipts.py`](make_receipts.py): the shops and the amounts are made up, and the VAT numbers have a correct check digit. The lines of the hardware store's receipt add up to 14.60, but its total says 15.60.

## Run

From the repository root:

```sh
./servicegraph examples/document-intake/pipeline.yaml
curl --data-binary @examples/document-intake/receipt-hardware.png -H 'Content-Type: image/png' http://localhost:8080/
```

```json
{
  "vendor": "FERRAMENTA ROSSI",
  "vat_number": "09876543217", "vat_number_read_by": "ocr",
  "date": "15/12/2026",
  "lines": [{"description": "Viti 4x40 (100 pz)", "amount": 6.9},
            {"description": "Colla vinilica 250 ml", "amount": 4.5},
            {"description": "Pennello 30 mm", "amount": 3.2}],
  "total": 15.6, "lines_sum": 14.6,
  "checks": {"lines_add_up": false, "total_printed": true, "date_shape": true, "vat_number": true},
  "failed": ["lines_add_up"],
  "sent_to": "review"
}
```

The café's receipt passes every check and is `"sent_to": "records"`. Each receipt took about 4.5 s, run on 17 December 2026 on an Apple M4 Pro: the OCR in Podman 5.8, Ollama 0.20.4 with `gemma3` on the machine. The receiver shows what reached each queue (http://localhost:8095/alerts).

## What the checks caught

In the first version, the VAT number was the model's. `gemma3` copied both of them with ten digits instead of eleven: it dropped the last digit, the check digit. The check-digit test failed both receipts, and both went to review. The model, which reads the picture as a whole, is good at structure (which line is the total, which lines are items) and less good at copying long numbers exactly. The graph now takes the VAT number from the OCR text, from the line that holds `IVA` and no `%`, and falls back to the model's copy only when OCR found none; `vat_number_read_by` says which. With that, the café's receipt passes and the hardware store's fails only for the sum, as it should.

The same idea is behind `total_printed`: the model's total must appear, as `8.00` or `15.60`, in what OCR read, so a total the model made up is caught.

## How the graph works

1. `read`, an ensemble: `ocr` (the text, lines top to bottom) and `fill-in` (the OpenAI node with the picture and a JSON schema: vendor, VAT number, date, lines with amounts, total; the system message says to copy, never compute).
2. `check`, a transform node: the VAT number from the OCR text, else the model's, then four checks. The sum is compared to the total within half a cent, as JSON numbers are doubles. `"%.2f".format([total])` is looked up in the OCR text. The date must match `DD/MM/YYYY`. The VAT check digit is the partita IVA algorithm: digits in odd places as they are, digits in even places doubled with 9 taken off above 9, and the eleventh digit making the sum a multiple of ten. `failed` lists the checks that did not pass.
3. A switch sends the record to `records` when nothing failed, to `review` otherwise; `reply` returns the record with where it went.

## Things to try

- **A real receipt**: photograph one, with the receipt filling the picture. Real ones bring the problems these drawn ones do not have: creases, curved paper, faded print.
- **Another document**: change the schema and the checks, for example an invoice whose VAT must be the rate times the taxable amount.
- **A stricter route**: send to review also records whose `vat_number_read_by` is `model`.

## Ports

8080 (the graph), 8088 (the OCR), 8095 (the receiver), 11434 (Ollama), 8090 (health).

## Clean up

```sh
docker compose down
```
