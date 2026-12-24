import { metricValue } from "./token-usage.mjs";

// Standard API rates in USD per million tokens, checked 2026-12-24.
// https://platform.claude.com/docs/en/about-claude/pricing
// No batch, regional, fast-mode or account-specific adjustments.
export const modelPrices = new Map();
function rates(input, output, read, write_5m, write_1h) {
  return {input, output, read, write_5m, write_1h};
}
function add(models, price) {
  for (const model of models) modelPrices.set("claude-"+model,price);
}
add(["fable-5-2","mythos-5-2"], rates(8,40,.20,10,16));
add(["fable-5-1","mythos-5-1"], rates(10,50,.25,12.5,20));
add(["fable-5","mythos-5"], rates(10,50,1,12.5,20));
add(["opus-5-6","opus-5-5"], rates(4,20,.2,5,8));
add(["opus-5","opus-4-8","opus-4-7","opus-4-6","opus-4-5"], rates(5,25,.5,6.25,10));
add(["opus-4-1","opus-4"], rates(15,75,1.5,18.75,30));
add(["sonnet-5-6","sonnet-5-5"], rates(2,10,.10,2.5,4));
add(["sonnet-5"], rates(2,10,.20,2.5,4));
add(["sonnet-4-6","sonnet-4-5","sonnet-4"], rates(3,15,.30,3.75,6));
add(["haiku-4-5"], rates(1,5,.10,1.25,2));
add(["haiku-5-5"], rates(.10,.50,.01,.125,.20));
const longPrompt = rates(.5,2.5,.05,.625,1);

export function standardPrice(model, over100k = false) {
  const name = model.replace(/-\d{8}$/, "");
  if (name === "claude-haiku-5-5" && over100k) return longPrompt;
  return modelPrices.get(name);
}

export function customPrice(prices, model) {
  return prices && Object.hasOwn(prices,model) ? prices[model] : undefined;
}

export function priceUsage(rows, prices) {
  return rows.map(row => {
    const {model, input_tokens:input=0, output_tokens:output=0, cache_read_input_tokens:read=0,
      cache_creation_input_tokens:write=0, cache_write_5m:short=0, cache_write_1h:long=0} = row;
    const total = metricValue(row,"total");
    const prompt = input + read + write;
    // Older snapshots may combine short and long prompts into one daily row.
    const ambiguous = row.over_100k == null && prompt > 100000 && row.requests !== 1
      && standardPrice(model) !== standardPrice(model,true);
    const price = customPrice(prices,model) ?? (ambiguous ? null : standardPrice(model,row.over_100k ?? prompt > 100000));
    if (!price) return {...row, cost:null, unpriced:total, missing:ambiguous ? "tier" : "rate"};
    const unpriced = write - short - long;
    const amount = input*price.input + output*price.output + read*price.read + short*price.write_5m + long*price.write_1h;
    return {...row, cost:unpriced && unpriced === total ? null : amount/1e6, unpriced, missing:unpriced ? "duration" : null};
  });
}
