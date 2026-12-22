# Enabling & Viewing Shadow Tests in LaunchDarkly

A step-by-step guide to configuring shadow testing for an AI Config served through `launchdarkly-ai-config`.

## 1. Create a shadow test (`Targeting` tab)

1. Open your AI Config (**Agents → Gateway LLM**) and select the **Targeting** tab for your environment.
2. Scroll below the **Default rule** to **Shadow tests** and click **+ Add shadow test**.

   ![Targeting tab showing Shadow tests section and + Add shadow test button](docs/shadow-evals/01-targeting-shadow-tests.png)

3. In the **New shadow test** panel, configure:
   - **Variation**: Candidate variation to run in the background (cannot be changed after saving).
   - **Sample**: Add one or more targeting rules (or the Default rule) and the percentage of matching requests to shadow.
   - **Run until**: Duration up to 365 days (defaults to 30 days).

   ![New shadow test configuration panel](docs/shadow-evals/02-new-shadow-test.png)

4. Click **Review and save**. The active shadow test appears under **Shadow tests** with its model, sample share, end date, and **View results** link.

   ![Active shadow test card under Shadow tests](docs/shadow-evals/03-active-shadow-test-card.png)

## 2. View shadow results (`Monitoring` tab)

1. Open the **Monitoring** tab (or click **View results** on the shadow test card under **Targeting**).
2. Check **Include shadow tests** at the top of the page so shadow runs appear in the cost and request charts.

   ![Monitoring tab with Include shadow tests checked](docs/shadow-evals/06-monitoring-include-shadow-tests.png)

3. Compare request counts, cost, and latency for your shadow variation alongside your served variations in the **Requests** chart and comparison table.

   ![Monitoring Requests chart and per-variation comparison table including shadow variation](docs/shadow-evals/07-monitoring-shadow-comparison.png)
