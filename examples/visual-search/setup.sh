#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Downloads what the example needs and does not keep in the repository:
#
# - models/clip-image.onnx, models/clip-text.onnx, models/tokenizer.json:
#   OpenAI's CLIP ViT-B/32 (MIT), the two halves quantized to 8 bits, as
#   converted to ONNX for Transformers.js (Xenova/clip-vit-base-patch32 on
#   Hugging Face; 89 and 65 MB), pinned to a revision and checked;
# - pictures/*.jpg: 22 photographs from Unsplash, CC0, as published on
#   Wikimedia Commons (Category:Unsplash), 960 pixels wide.

set -eu
cd "$(dirname "$0")"
UA="servicegraph-examples/1.0 (https://github.com/scc-digitalhub/digitalhub-servicegraph)"
HF="https://huggingface.co/Xenova/clip-vit-base-patch32/resolve/6b7c523703ae26e39be4b03774966f8571c7f523"
COMMONS="https://upload.wikimedia.org/wikipedia/commons/thumb"

mkdir -p models pictures

fetch() {  # file url sha256
	[ -f "models/$1" ] && return
	echo "Downloading $1"
	curl -fsSL -o "models/$1.part" "$2"
	actual=$(shasum -a 256 "models/$1.part" 2>/dev/null || sha256sum "models/$1.part")
	case "$actual" in
	"$3"*) mv "models/$1.part" "models/$1" ;;
	*) echo "Checksum mismatch for $1" >&2; rm -f "models/$1.part"; exit 1 ;;
	esac
}
fetch clip-image.onnx "$HF/onnx/vision_model_quantized.onnx" 583fd1110a514667812fee7d684952aaf82a99b959760c8d7dca7e0ab9839299
fetch clip-text.onnx "$HF/onnx/text_model_quantized.onnx" 73baab855d406190da9faa498cfedf65f15cf309f4cc7385b7b032e6d08e5c3a
fetch tokenizer.json "$HF/tokenizer.json" f7f3b7af117d467b58374797691a6438d3e6b9e9cef800dfd5dced7f697a90cd

get() {
	[ -f "pictures/$1" ] || { curl -fsSL -A "$UA" -o "pictures/$1" "$COMMONS/$2"; sleep 1; }
}
echo "Downloading the pictures"
get beyond-the-cosmos.jpg "6/60/Beyond_the_Cosmos_%28Unsplash%29.jpg/960px-Beyond_the_Cosmos_%28Unsplash%29.jpg"
get birthday-banner.jpg "7/71/Birthday_banner_%28Unsplash%29.jpg/960px-Birthday_banner_%28Unsplash%29.jpg"
get black-and-white-computer-desk.jpg "c/c6/Black_and_white_computer_desk_%28Unsplash%29.jpg/960px-Black_and_white_computer_desk_%28Unsplash%29.jpg"
get black-and-white-facade.jpg "9/9f/Black_and_white_facade_%28Unsplash%29.jpg/960px-Black_and_white_facade_%28Unsplash%29.jpg"
get black-and-white-love.jpg "a/ac/Black_and_white_love_%28Unsplash%29.jpg/960px-Black_and_white_love_%28Unsplash%29.jpg"
get black-white-concrete-interior.jpg "c/c6/Black_white_concrete_interior_%28Unsplash%29.jpg/960px-Black_white_concrete_interior_%28Unsplash%29.jpg"
get bleak-city-street.jpg "0/06/Bleak_city_street_%28Unsplash%29.jpg/960px-Bleak_city_street_%28Unsplash%29.jpg"
get blue-and-white-party-straws-in-mason-jars.jpg "1/1f/Blue_and_White_Party_Straws_in_Mason_Jars_%28Unsplash%29.jpg/960px-Blue_and_White_Party_Straws_in_Mason_Jars_%28Unsplash%29.jpg"
get blue-curtain.jpg "1/1b/Blue_curtain_%28Unsplash%29.jpg/960px-Blue_curtain_%28Unsplash%29.jpg"
get blue-letters.jpg "2/24/Blue_letters_%28Unsplash%29.jpg/960px-Blue_letters_%28Unsplash%29.jpg"
get blue-truck-and-yellow-building.jpg "2/2e/Blue_truck_and_yellow_building_%28Unsplash%29.jpg/960px-Blue_truck_and_yellow_building_%28Unsplash%29.jpg"
get boho-garden.jpg "a/a6/Boho_garden_%28Unsplash%29.jpg/960px-Boho_garden_%28Unsplash%29.jpg"
get bokeh-effect.jpg "6/6d/Bokeh_effect_%28Unsplash%29.jpg/960px-Bokeh_effect_%28Unsplash%29.jpg"
get bookshelf-and-blue-couch.jpg "5/52/Bookshelf_and_blue_couch_%28Unsplash%29.jpg/960px-Bookshelf_and_blue_couch_%28Unsplash%29.jpg"
get boy-running-in-field.jpg "f/f9/Boy_running_in_field_%28Unsplash%29.jpg/960px-Boy_running_in_field_%28Unsplash%29.jpg"
get bridge-into-a-green-thicket.jpg "0/0d/Bridge_into_a_green_thicket_%28Unsplash%29.jpg/960px-Bridge_into_a_green_thicket_%28Unsplash%29.jpg"
get brown-apartment-building.jpg "2/24/Brown_Apartment_Building_%28Unsplash%29.jpg/960px-Brown_Apartment_Building_%28Unsplash%29.jpg"
get brush-stack.jpg "7/7d/Brush_stack_%28Unsplash%29.jpg/960px-Brush_stack_%28Unsplash%29.jpg"
get businessman-on-a-rainy-day.jpg "d/d7/Businessman_on_a_rainy_day_%28Unsplash%29.jpg/960px-Businessman_on_a_rainy_day_%28Unsplash%29.jpg"
get businessman-on-stairs.jpg "9/93/Businessman_on_stairs_%28Unsplash%29.jpg/960px-Businessman_on_stairs_%28Unsplash%29.jpg"
get dance-club.jpg "c/ce/Dance_club_%28Unsplash%29.jpg/960px-Dance_club_%28Unsplash%29.jpg"
get plants-and-books.jpg "2/28/Plants_and_Books_%28Unsplash%29.jpg/960px-Plants_and_Books_%28Unsplash%29.jpg"

echo "Ready: models/, pictures/ ($(ls pictures | wc -l | tr -d ' ') pictures)"
