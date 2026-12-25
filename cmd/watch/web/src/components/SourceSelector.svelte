<script lang="ts">
  import { viewModel, graphStore } from '../lib/stores/graphStore';
  import { groupSourceOptions } from '../lib/viewer/viewerState';

  function handleChange(event: Event) {
    const target = event.target as HTMLSelectElement;
    graphStore.onSourceChange(target.value);
  }

  // Saved sessions group by run or by removed worktree; live sources stay top-level.
  $: blocks = groupSourceOptions($viewModel.sourceOptions);
</script>

<select
  id="snapshot-source"
  class="h-9 cursor-pointer rounded-[10px] bg-muted px-3 text-xs font-medium text-foreground outline-none transition-colors hover:bg-tab-active focus-visible:outline-2 focus-visible:outline-ring"
  value={$viewModel.sourceValue}
  onchange={handleChange}
>
  {#each blocks as block}
    {#if block.group}
      <optgroup label={block.group}>
        {#each block.options as option}
          <option value={option.value}>{option.text}</option>
        {/each}
      </optgroup>
    {:else}
      {#each block.options as option}
        <option value={option.value}>{option.text}</option>
      {/each}
    {/if}
  {/each}
</select>
