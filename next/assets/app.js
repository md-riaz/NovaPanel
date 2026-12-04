document.addEventListener('alpine:init', () => {
  Alpine.data('panelNav', () => ({
    open: false,
    init() { if (this.$refs.trigger) this.$refs.trigger.hidden = false; },
    get expanded() { return String(this.open); },
    get navClass() { return this.open ? '' : 'nav-closed'; },
    toggle() { this.open = !this.open; },
    dismiss() {
      if (this.open && this.$refs.trigger?.getClientRects().length) {
        this.open = false;
        this.$refs.trigger.focus();
      }
    },
  }));
});
