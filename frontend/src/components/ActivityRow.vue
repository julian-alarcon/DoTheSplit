<script setup lang="ts">
// One row in the group activity feed: who did what, what it was, when, and the
// amount. Links to the expense/settlement detail page.
import { computed } from "vue";
import { RouterLink } from "vue-router";
import { useGroupMembers } from "@/composables/useGroupMembers";
import { formatMoney } from "@/lib/currencies";
import { shortName } from "@/lib/short-name";
import type { components } from "@/lib/api/schema";
import Icon from "@/components/Icon.vue";
import CategoryIcon from "@/components/CategoryIcon.vue";
import MemberAvatar from "@/components/MemberAvatar.vue";

type ActivityItem = components["schemas"]["ActivityItem"];
type GroupMember = components["schemas"]["GroupMember"];

const props = defineProps<{
  item: ActivityItem;
  groupId: string;
  viewerId: string;
  members: GroupMember[];
  unread?: boolean;
}>();

const { memberByID, nameByID } = useGroupMembers(() => props.members);

const isSettlement = computed(() => props.item.targetKind === "settlement");
const href = computed(() =>
  isSettlement.value
    ? `/groups/${props.groupId}/settlements/${props.item.targetId}`
    : `/groups/${props.groupId}/expenses/${props.item.targetId}`,
);

const who = computed(() => {
  const { actor, recurring } = props.item;
  if (!actor) return recurring ? "Recurring" : "System";
  if (actor.userId === props.viewerId) return "You";
  return shortName(actor.displayName);
});

const verb = computed(() => {
  const a = props.item.action;
  if (a.endsWith(".created")) return "added";
  if (a.endsWith(".updated")) return "updated";
  if (a.endsWith(".restored")) return "restored";
  return "deleted";
});

const recurringPrefix = computed(() => props.item.recurring && props.item.action === "expense.created");

const dateFmt = new Intl.DateTimeFormat(undefined, {
  year: "numeric",
  month: "short",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
});

const fromMember = computed(() => (props.item.fromUserId ? memberByID.value.get(props.item.fromUserId) : undefined));
const toMember = computed(() => (props.item.toUserId ? memberByID.value.get(props.item.toUserId) : undefined));
</script>

<template>
  <li>
    <RouterLink :to="href" class="flex items-center justify-between gap-3 border-l-2 py-2.5 pr-1 pl-2 transition-colors hover:bg-hover-surface focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring" :class="unread ? 'border-primary' : 'border-transparent'">
      <div class="flex min-w-0 items-center gap-3">
        <span v-if="isSettlement" class="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-emerald-100 text-emerald-700 dark:bg-emerald-900 dark:text-emerald-300" title="Settlement">
          <Icon name="arrow-right" :size="16" />
        </span>
        <span v-else class="inline-flex h-8 w-8 shrink-0 items-center justify-center" :title="item.categorySlug ?? ''">
          <CategoryIcon :slug="item.categorySlug" :group-label="item.categoryGroupLabel" :size="32" />
        </span>
        <div class="flex min-w-0 flex-col gap-0.5">
          <div class="flex min-w-0 items-center gap-1.5 text-sm">
            <MemberAvatar
              v-if="item.actor"
              :user-id="item.actor.userId"
              :display-name="item.actor.displayName"
              :has-avatar="item.actor.hasAvatar"
              :avatar-updated-at="item.actor.avatarUpdatedAt"
              :size="16"
            />
            <span class="min-w-0 truncate">
              <span v-if="recurringPrefix" class="font-medium text-muted-foreground">New recurring expense: </span>
              <span class="font-medium">{{ who }}</span>
              <span class="text-muted-foreground">&nbsp;{{ verb }}</span>
            </span>
          </div>

          <div v-if="isSettlement" class="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-sm">
            <span class="inline-flex min-w-0 items-center gap-1">
              <MemberAvatar
                :user-id="item.fromUserId ?? ''"
                :display-name="fromMember?.displayName ?? '?'"
                :has-avatar="fromMember?.hasAvatar"
                :avatar-updated-at="fromMember?.avatarUpdatedAt"
                :size="16"
              />
              <span class="truncate font-medium">{{ shortName(nameByID.get(item.fromUserId ?? "")) }}</span>
            </span>
            <span class="text-muted-foreground">paid</span>
            <span class="inline-flex min-w-0 items-center gap-1">
              <MemberAvatar
                :user-id="item.toUserId ?? ''"
                :display-name="toMember?.displayName ?? '?'"
                :has-avatar="toMember?.hasAvatar"
                :avatar-updated-at="toMember?.avatarUpdatedAt"
                :size="16"
              />
              <span class="truncate font-medium">{{ shortName(nameByID.get(item.toUserId ?? "")) }}</span>
            </span>
            <span v-if="item.description" class="min-w-0 basis-full truncate text-[11px] text-muted-foreground">{{ item.description }}</span>
          </div>
          <span v-else class="min-w-0 truncate text-sm font-medium">&ldquo;{{ item.description }}&rdquo;</span>

          <span class="text-[11px] tabular-nums text-muted-foreground">{{ dateFmt.format(new Date(item.occurredAt)) }}</span>
        </div>
      </div>
      <span class="shrink-0 text-base tabular-nums [font-family:var(--font-mono)]">{{ formatMoney(item.amountCents, item.currency) }}</span>
    </RouterLink>
  </li>
</template>
